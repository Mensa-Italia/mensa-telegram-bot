package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func TestMembersAddFindRemove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string) (n int) {
		t.Helper()
		if err := st.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(`TRUNCATE public.users, public.groups, public.groups_associations, public.pending_removals`)

	// Signed out: nothing is reachable.
	if rec := e.do("POST", "/admin/members/remove", url.Values{"id": {"5"}}, nil); rec.Code != 303 {
		t.Fatalf("signed out: %d", rec.Code)
	}
	cookie := e.signIn()

	add := url.Values{
		"telegram_id": {"5"}, "email": {"Grace@Example.org"}, "member_number": {"42"},
		"first_name": {"Grace"}, "last_name": {"Hopper"}, "language": {"en"}, "international": {"1"},
	}
	if rec := e.do("POST", "/admin/members", add, cookie); rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("POST", "/admin/members", add, cookie); rec.Code != 409 {
		t.Fatalf("same e-mail again: %d", rec.Code)
	}
	add.Set("email", "other@example.org")
	if rec := e.do("POST", "/admin/members", add, cookie); rec.Code != 409 || !strings.Contains(rec.Body.String(), "Telegram ID is already") {
		t.Fatalf("same Telegram ID again: %d", rec.Code)
	}

	for _, q := range []string{"5", "42", "grace@example.org", "ce hop"} {
		rec := e.do("POST", "/admin/members/search", url.Values{"q": {q}}, cookie)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Grace Hopper") {
			t.Fatalf("search %q: %d", q, rec.Code)
		}
	}
	if rec := e.do("POST", "/admin/members/search", url.Values{"q": {"%"}}, cookie); !strings.Contains(rec.Body.String(), "Nobody matches") {
		t.Fatal("% must not be a wildcard")
	}

	exec(`INSERT INTO public.groups (group_id, status) VALUES (-1, 'admin'), (-2, 'admin')`)
	exec(`INSERT INTO public.groups_associations (user_id, group_id) VALUES (5, -1), (5, -2)`)

	// The review page changes nothing.
	if rec := e.do("POST", "/admin/members/remove/review", url.Values{"id": {"5"}}, cookie); rec.Code != 200 || count(`SELECT count(*) FROM public.users`) != 1 {
		t.Fatalf("review: %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/members/remove", url.Values{"id": {"5"}}, cookie); rec.Code != 200 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if count(`SELECT count(*) FROM public.users`) != 0 || count(`SELECT count(*) FROM public.pending_removals WHERE user_id = 5 AND attempts = 0`) != 2 {
		t.Fatal("the row must go and both groups must be queued")
	}
	if rec := e.do("POST", "/admin/members/remove", url.Values{"id": {"5"}}, cookie); rec.Code != 404 {
		t.Fatalf("remove twice: %d", rec.Code)
	}
}
