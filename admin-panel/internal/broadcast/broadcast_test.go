package broadcast

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/testpg"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/tg"
)

var (
	ownerDSN string
	st       *store.Store
)

func TestMain(m *testing.M) {
	dsn, stop, err := testpg.Start(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "broadcast: no postgres (is Docker running?), DB tests will skip: %v\n", err)
		os.Exit(m.Run())
	}
	ownerDSN = dsn
	if st, err = store.Open(context.Background(), dsn); err != nil {
		panic(err)
	}
	code := m.Run()
	st.Close()
	stop()
	os.Exit(code)
}

func exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := st.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// setup creates n members: ids 1..n, languages cycling it, en, "", de, fr (so 1 it, 2 en,
// 3 "", 4 de, 5 fr, 6 it, ...).
func setup(t *testing.T, n int) {
	t.Helper()
	if st == nil {
		t.Skip("no postgres available")
	}
	exec(t, `TRUNCATE admin_panel.broadcasts CASCADE`)
	exec(t, `TRUNCATE public.users CASCADE`)
	langs := []string{"it", "en", "", "de", "fr"}
	for i := 1; i <= n; i++ {
		exec(t, `INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, language)
			VALUES ($1, $2, 'A', 'B', $1, $3)`, i, fmt.Sprintf("u%d@mensa.it", i), langs[(i-1)%len(langs)])
	}
}

type fakeSender struct {
	mu      sync.Mutex
	got     map[int64][]string
	errs    map[int64]error // permanent errors
	limit   map[int64]int   // number of 429s before success
	onSend  func(chatID int64)
	blockCh chan struct{} // if set, Send blocks until ctx ends
}

func newFake() *fakeSender {
	return &fakeSender{got: map[int64][]string{}, errs: map[int64]error{}, limit: map[int64]int{}}
}

func (f *fakeSender) Send(ctx context.Context, chatID int64, html string) error {
	if f.onSend != nil {
		f.onSend(chatID)
	}
	if f.blockCh != nil {
		<-ctx.Done()
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.limit[chatID] > 0 {
		f.limit[chatID]--
		return &tg.APIError{Code: 429, Description: "Too Many Requests", RetryAfter: time.Millisecond}
	}
	if err := f.errs[chatID]; err != nil {
		return err
	}
	f.got[chatID] = append(f.got[chatID], html)
	return nil
}

func worker(s tg.Sender) *Worker {
	return (&Worker{Pool: st.Pool, Sender: s, PerSecond: 10000}).Init()
}

func counts(t *testing.T, id int64) map[string]int64 {
	t.Helper()
	b, err := Get(context.Background(), st.Pool, id)
	if err != nil {
		t.Fatal(err)
	}
	return b.Counts
}

var texts = Texts{"it": "Ciao", "en": "Hello", "de": "Hallo"}

func TestPlainTextIsEscapedAtSendTime(t *testing.T) {
	setup(t, 1)
	id, _ := Start(context.Background(), st.Pool, 1, Texts{"it": "Ci vediamo <3"}, FormatPlain)
	f := newFake()
	worker(f).drain(context.Background())
	if f.got[1][0] != "Ci vediamo &lt;3" {
		t.Fatalf("sent %q", f.got[1][0])
	}
	b, _ := Get(context.Background(), st.Pool, id)
	if b.Texts["it"] != "Ci vediamo <3" || b.Format != FormatPlain {
		t.Fatalf("stored %+v: must keep the text as typed", b)
	}
}

func TestDeliversEveryoneOnceInTheirLanguage(t *testing.T) {
	setup(t, 10)
	f := newFake()
	f.errs[4] = &tg.APIError{Code: 403, Description: "Forbidden: bot was blocked by the user"}
	f.errs[7] = &tg.APIError{Code: 400, Description: "Bad Request: chat not found"}
	f.limit[2] = 2 // two 429s, then delivered

	id, err := Start(context.Background(), st.Pool, 1, texts, FormatPlain)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker(f).drain(context.Background()); err != nil {
		t.Fatal(err)
	}

	want := map[int64]string{1: "Ciao", 2: "Hello", 3: "Ciao", 5: "Ciao", 6: "Ciao", 8: "Ciao", 9: "Hallo", 10: "Ciao"}
	for id, text := range want {
		if got := f.got[id]; len(got) != 1 || got[0] != text {
			t.Errorf("member %d: got %q, want exactly one %q", id, got, text)
		}
	}
	if len(f.got[4])+len(f.got[7]) != 0 {
		t.Error("blocked/failed members recorded as delivered")
	}
	c := counts(t, id)
	if c[Sent] != 8 || c[Blocked] != 1 || c[Failed] != 1 || c[Pending] != 0 {
		t.Fatalf("counts %v", c)
	}
	b, _ := Get(context.Background(), st.Pool, id)
	if b.Status != StatusDone || b.Total != 10 || b.FinishedAt == nil {
		t.Fatalf("broadcast %+v", b)
	}
}

func TestRecipientsAreFrozenAtStart(t *testing.T) {
	setup(t, 3)
	id, _ := Start(context.Background(), st.Pool, 1, texts, FormatPlain)
	exec(t, `INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number) VALUES (99, 'late@mensa.it', 'L', 'L', 99)`)
	f := newFake()
	worker(f).drain(context.Background())
	if len(f.got[99]) != 0 {
		t.Fatal("a member who registered after the start was included")
	}
	if c := counts(t, id); c[Sent] != 3 {
		t.Fatalf("counts %v", c)
	}
}

func TestOnlyOneSendingAtATime(t *testing.T) {
	setup(t, 2)
	if _, err := Start(context.Background(), st.Pool, 1, texts, FormatPlain); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(context.Background(), st.Pool, 1, texts, FormatPlain); !errors.Is(err, ErrAlreadySending) {
		t.Fatalf("second start: %v", err)
	}
}

func TestCancelStopsTheRest(t *testing.T) {
	setup(t, 100)
	id, _ := Start(context.Background(), st.Pool, 1, texts, FormatPlain)
	f := newFake()
	n := 0
	f.onSend = func(int64) {
		if n++; n == 30 {
			Cancel(context.Background(), st.Pool, id)
		}
	}
	worker(f).drain(context.Background())
	c := counts(t, id)
	if c[Sent] >= 100 || c[Sent] < 30 || c[Pending] == 0 || c[Sent]+c[Pending] != 100 {
		t.Fatalf("cancel did not stop it: %v", c)
	}
	if b, _ := Get(context.Background(), st.Pool, id); b.Status != StatusCancelled {
		t.Fatalf("status %s", b.Status)
	}
}

// The core guarantee: a crash mid-send never causes a second delivery.
func TestShutdownMidSendNeverResends(t *testing.T) {
	setup(t, 5)
	id, _ := Start(context.Background(), st.Pool, 1, texts, FormatPlain)

	// First process: delivers 2, then hangs inside Send for member 3 and is shut down.
	ctx, cancel := context.WithCancel(context.Background())
	f1 := newFake()
	f1.onSend = func(chatID int64) {
		if chatID == 3 {
			f1.blockCh = make(chan struct{})
			go cancel()
		}
	}
	worker(f1).drain(ctx)
	if c := counts(t, id); c[Sent] != 2 || c[Unknown] != 1 || c[Pending] != 2 {
		t.Fatalf("after shutdown: %v", c)
	}

	// Simulate a hard kill too: a row left 'inflight' by a process that never got to settle it.
	exec(t, `UPDATE admin_panel.broadcast_recipients SET status = 'inflight' WHERE broadcast_id = $1 AND telegram_id = 4`, id)

	// Second process: resumes.
	f2 := newFake()
	ctx2, cancel2 := context.WithCancel(context.Background())
	w := worker(f2)
	done := make(chan struct{})
	go func() { w.Run(ctx2); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, _ := Get(context.Background(), st.Pool, id); b.Status == StatusDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("resume did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel2()
	<-done

	for _, m := range []int64{1, 2, 3, 4} {
		if len(f2.got[m]) != 0 {
			t.Errorf("member %d was sent to again after the restart", m)
		}
	}
	if len(f2.got[5]) != 1 {
		t.Error("the remaining member was not delivered on resume")
	}
	if c := counts(t, id); c[Sent] != 3 || c[Unknown] != 2 {
		t.Fatalf("final counts: %v", c)
	}
}

func TestRateIsRespected(t *testing.T) {
	setup(t, 6)
	Start(context.Background(), st.Pool, 1, texts, FormatPlain)
	w := (&Worker{Pool: st.Pool, Sender: newFake(), PerSecond: 20}).Init()
	start := time.Now()
	w.drain(context.Background())
	// 6 sends at 20/s: at least 5 intervals of 50ms.
	if el := time.Since(start); el < 250*time.Millisecond {
		t.Fatalf("6 sends took %v: faster than 20/s", el)
	}
}

func TestValidate(t *testing.T) {
	if err := (Texts{"en": "x"}).Validate(); err == nil {
		t.Error("missing IT text accepted")
	}
	long := make([]rune, MaxLen+1)
	for i := range long {
		long[i] = 'a'
	}
	if err := (Texts{"it": "x", "de": string(long)}).Validate(); err == nil {
		t.Error("over-long text accepted")
	}
	if Render(FormatPlain, `<3 & "c'è"`) != `&lt;3 &amp; "c'è"` {
		t.Error("plain text: only & < > must be escaped")
	}
	if Render(FormatHTML, "<b>x</b>") != "<b>x</b>" {
		t.Error("html must be sent as written")
	}
	if (Texts{"it": "a", "en": "  "}).For("en") != "a" {
		t.Error("blank text must fall back to IT")
	}
}

func TestAudience(t *testing.T) {
	setup(t, 5)
	a, err := CountAudience(context.Background(), st.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if a.Total != 5 || a.ByLanguage["it"] != 2 || a.ByLanguage["fr"] != 1 {
		t.Fatalf("%+v", a)
	}
}

func TestGetMissing(t *testing.T) {
	setup(t, 0)
	if _, err := Get(context.Background(), st.Pool, 12345); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("%v", err)
	}
}
