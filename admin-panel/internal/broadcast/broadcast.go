// Package broadcast sends one message to every active member, in their language.
//
// "Active" means every row in the bot's users table: the bot's sweep removes members whose
// membership expired, and /elimina deletes profiles outright.
//
// Guarantees:
//   - The recipient list is frozen when the broadcast starts (copied into
//     admin_panel.broadcast_recipients), so it is resumable and a member who registers
//     mid-send is not half-included.
//   - NOBODY GETS IT TWICE. A recipient is marked 'inflight' before the send and
//     'sent'/'failed'/'blocked' after. If the process dies in between, the resume marks the
//     row 'unknown' instead of sending again: a lost message beats a duplicate.
//   - It shares the bot's token, and Telegram's ~30 msg/s limit is per token. The default
//     rate leaves most of it to the bot, and a 429 pauses the whole broadcast.
package broadcast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/tg"
)

// Languages the bot speaks (Tolgee), in display order. The first is the fallback.
var Languages = []string{"it", "en", "es", "de"}

// MaxLen is Telegram's limit on one message.
const MaxLen = 4096

// Recipient states.
const (
	Pending  = "pending"
	Inflight = "inflight"
	Sent     = "sent"
	Failed   = "failed"
	Blocked  = "blocked"
	Unknown  = "unknown" // the process stopped mid-send: maybe delivered, never retried
)

// Broadcast states.
const (
	StatusSending   = "sending"
	StatusDone      = "done"
	StatusCancelled = "cancelled"
)

// ErrAlreadySending means another broadcast is still going.
var ErrAlreadySending = errors.New("another broadcast is still sending")

// Texts maps a language to its message. Texts[Languages[0]] is required; the others fall
// back to it.
type Texts map[string]string

// For returns the text a member with language lang receives.
func (t Texts) For(lang string) string {
	if s := strings.TrimSpace(t[lang]); s != "" {
		return t[lang]
	}
	return t[Languages[0]]
}

// Validate checks the texts before anything is sent.
func (t Texts) Validate() error {
	if strings.TrimSpace(t[Languages[0]]) == "" {
		return fmt.Errorf("the %s text is required: it is also the fallback for every other language", strings.ToUpper(Languages[0]))
	}
	for _, l := range Languages {
		if n := len([]rune(t[l])); n > MaxLen {
			return fmt.Errorf("the %s text is %d characters; Telegram allows %d", strings.ToUpper(l), n, MaxLen)
		}
	}
	return nil
}

// Formats of a broadcast's texts.
const (
	FormatPlain = "plain" // escaped at send time: a "<3" cannot make Telegram reject it
	FormatHTML  = "html"  // Telegram's HTML subset, sent as written
)

// Render turns a text as typed into what is sent to Telegram (parse_mode HTML). Telegram
// only needs &, < and > escaped.
func Render(format, text string) string {
	if format == FormatHTML {
		return text
	}
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
}

// Audience is how many members would receive a broadcast, per language.
type Audience struct {
	Total      int64
	ByLanguage map[string]int64 // includes languages outside Languages, which get the fallback
}

// CountAudience counts the members a broadcast would reach right now.
func CountAudience(ctx context.Context, pool *pgxpool.Pool) (Audience, error) {
	a := Audience{ByLanguage: map[string]int64{}}
	rows, err := pool.Query(ctx, `SELECT COALESCE(NULLIF(language, ''), $1), count(*) FROM public.users GROUP BY 1`, Languages[0])
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var l string
		var n int64
		if err := rows.Scan(&l, &n); err != nil {
			return a, err
		}
		a.ByLanguage[l] = n
		a.Total += n
	}
	return a, rows.Err()
}

// Start creates a broadcast and freezes its recipient list, in one transaction. texts are
// stored as typed; format says how to render them at send time.
func Start(ctx context.Context, pool *pgxpool.Pool, adminID int64, texts Texts, format string) (int64, error) {
	if err := texts.Validate(); err != nil {
		return 0, err
	}
	if format != FormatHTML {
		format = FormatPlain
	}
	raw, err := json.Marshal(texts)
	if err != nil {
		return 0, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO admin_panel.broadcasts (created_by, status, texts, format) VALUES ($1, $2, $3, $4) RETURNING id`,
		adminID, StatusSending, raw, format).Scan(&id)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // broadcasts_one_sending
		return 0, ErrAlreadySending
	}
	if err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO admin_panel.broadcast_recipients (broadcast_id, telegram_id, language)
		SELECT $1, telegram_id, COALESCE(NULLIF(language, ''), $2) FROM public.users`, id, Languages[0])
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE admin_panel.broadcasts SET total = $2 WHERE id = $1`, id, tag.RowsAffected()); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// Cancel stops a sending broadcast. Recipients not reached yet stay 'pending'.
func Cancel(ctx context.Context, pool *pgxpool.Pool, id int64) error {
	_, err := pool.Exec(ctx, `UPDATE admin_panel.broadcasts SET status = $2, finished_at = now() WHERE id = $1 AND status = $3`,
		id, StatusCancelled, StatusSending)
	return err
}

// Summary is one broadcast with its progress.
type Summary struct {
	ID         int64
	CreatedBy  int64
	CreatedAt  time.Time
	FinishedAt *time.Time
	Status     string
	Texts      Texts
	Format     string
	Total      int64
	Counts     map[string]int64 // recipient state -> count
}

// Done is how many recipients are settled (not pending or inflight).
func (s Summary) Done() int64 {
	return s.Total - s.Counts[Pending] - s.Counts[Inflight]
}

// Percent is the share of recipients settled.
func (s Summary) Percent() float64 {
	if s.Total == 0 {
		return 100
	}
	return float64(s.Done()) * 100 / float64(s.Total)
}

// Get returns one broadcast.
func Get(ctx context.Context, pool *pgxpool.Pool, id int64) (Summary, error) {
	list, err := list(ctx, pool, `WHERE b.id = $1`, id)
	if err != nil {
		return Summary{}, err
	}
	if len(list) == 0 {
		return Summary{}, pgx.ErrNoRows
	}
	return list[0], nil
}

// List returns the most recent broadcasts.
func List(ctx context.Context, pool *pgxpool.Pool) ([]Summary, error) {
	return list(ctx, pool, `ORDER BY b.id DESC LIMIT 50`)
}

func list(ctx context.Context, pool *pgxpool.Pool, tail string, args ...any) ([]Summary, error) {
	rows, err := pool.Query(ctx, `SELECT b.id, b.created_by, b.created_at, b.finished_at, b.status, b.texts, b.format, b.total,
		COALESCE((SELECT jsonb_object_agg(status, n) FROM (
			SELECT status, count(*) AS n FROM admin_panel.broadcast_recipients r WHERE r.broadcast_id = b.id GROUP BY status) c), '{}')
		FROM admin_panel.broadcasts b `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var s Summary
		var texts, counts []byte
		if err := rows.Scan(&s.ID, &s.CreatedBy, &s.CreatedAt, &s.FinishedAt, &s.Status, &texts, &s.Format, &s.Total, &counts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(texts, &s.Texts); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(counts, &s.Counts); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Worker delivers sending broadcasts. Run exactly one (the panel runs one replica).
type Worker struct {
	Pool   *pgxpool.Pool
	Sender tg.Sender
	// PerSecond is the send rate. Telegram allows ~30/s per token, shared with the bot.
	PerSecond float64
	Log       *slog.Logger

	wake chan struct{}
}

// Wake makes Run look for work now instead of at its next poll.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Init must be called before Wake or Run.
func (w *Worker) Init() *Worker {
	w.wake = make(chan struct{}, 1)
	if w.PerSecond <= 0 {
		w.PerSecond = 10
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
	return w
}

// Run delivers broadcasts until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	// A previous process died mid-send: those rows may or may not have been delivered.
	if tag, err := w.Pool.Exec(ctx, `UPDATE admin_panel.broadcast_recipients SET status = $1, error = 'panel restarted mid-send', updated_at = now()
		WHERE status = $2`, Unknown, Inflight); err != nil {
		w.Log.Error("broadcast: could not settle in-flight rows", "error", err)
	} else if tag.RowsAffected() > 0 {
		w.Log.Warn("broadcast: marked in-flight recipients as unknown after a restart (not resent)", "count", tag.RowsAffected())
	}

	poll := time.NewTicker(10 * time.Second)
	defer poll.Stop()
	for {
		if err := w.drain(ctx); err != nil && ctx.Err() == nil {
			w.Log.Error("broadcast: worker error", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-poll.C:
		}
	}
}

// drain sends the current broadcast until it is finished, cancelled or ctx ends.
func (w *Worker) drain(ctx context.Context) error {
	var id int64
	var raw []byte
	var format string
	err := w.Pool.QueryRow(ctx, `SELECT id, texts, format FROM admin_panel.broadcasts WHERE status = $1`, StatusSending).Scan(&id, &raw, &format)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var texts Texts
	if err := json.Unmarshal(raw, &texts); err != nil {
		return err
	}
	w.Log.Info("broadcast: sending", "broadcast_id", id)

	interval := time.Duration(float64(time.Second) / w.PerSecond)
	next := time.Now()
	for {
		// Re-read the status each batch, so a cancel takes effect within one batch.
		var status string
		if err := w.Pool.QueryRow(ctx, `SELECT status FROM admin_panel.broadcasts WHERE id = $1`, id).Scan(&status); err != nil {
			return err
		}
		if status != StatusSending {
			w.Log.Info("broadcast: stopped", "broadcast_id", id, "status", status)
			return nil
		}

		rows, err := w.Pool.Query(ctx, `SELECT telegram_id, language FROM admin_panel.broadcast_recipients
			WHERE broadcast_id = $1 AND status = $2 ORDER BY telegram_id LIMIT 25`, id, Pending)
		if err != nil {
			return err
		}
		type rcpt struct {
			id   int64
			lang string
		}
		var batch []rcpt
		for rows.Next() {
			var r rcpt
			if err := rows.Scan(&r.id, &r.lang); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			_, err := w.Pool.Exec(ctx, `UPDATE admin_panel.broadcasts SET status = $2, finished_at = now() WHERE id = $1 AND status = $3`,
				id, StatusDone, StatusSending)
			w.Log.Info("broadcast: finished", "broadcast_id", id)
			return err
		}

		for _, r := range batch {
			if err := sleepUntil(ctx, next); err != nil {
				return err
			}
			next = time.Now().Add(interval)
			if err := w.deliver(ctx, id, r.id, Render(format, texts.For(r.lang))); err != nil {
				return err
			}
		}
	}
}

// deliver sends to one recipient. It returns an error only for database failures and
// cancellation; a Telegram failure is recorded on the row.
func (w *Worker) deliver(ctx context.Context, broadcastID, chatID int64, text string) error {
	if _, err := w.Pool.Exec(ctx, `UPDATE admin_panel.broadcast_recipients SET status = $3, updated_at = now()
		WHERE broadcast_id = $1 AND telegram_id = $2`, broadcastID, chatID, Inflight); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		err := w.Sender.Send(ctx, chatID, text)
		if wait := tg.RetryAfter(err); wait > 0 && attempt < 5 {
			// Not delivered: safe to retry. Back off for everyone, since the limit is the token's.
			w.Log.Warn("broadcast: rate limited by Telegram", "retry_after", wait.String())
			if err := sleepUntil(ctx, time.Now().Add(wait)); err != nil {
				return w.settle(context.WithoutCancel(ctx), broadcastID, chatID, Pending, "")
			}
			continue
		}
		if ctx.Err() != nil {
			// Shutting down mid-call: we cannot know whether it arrived.
			return w.settle(context.WithoutCancel(ctx), broadcastID, chatID, Unknown, "panel stopped mid-send")
		}
		switch {
		case err == nil:
			return w.settle(ctx, broadcastID, chatID, Sent, "")
		case tg.Blocked(err):
			return w.settle(ctx, broadcastID, chatID, Blocked, err.Error())
		default:
			return w.settle(ctx, broadcastID, chatID, Failed, err.Error())
		}
	}
}

func (w *Worker) settle(ctx context.Context, broadcastID, chatID int64, status, msg string) error {
	_, err := w.Pool.Exec(ctx, `UPDATE admin_panel.broadcast_recipients SET status = $3, error = $4, updated_at = now()
		WHERE broadcast_id = $1 AND telegram_id = $2`, broadcastID, chatID, status, msg)
	if err == nil && status == Unknown {
		return context.Canceled
	}
	return err
}

func sleepUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
