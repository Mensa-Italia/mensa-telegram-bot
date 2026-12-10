package database

import (
	"bytes"
	"context"
	"testing"
)

// The session must survive between calls, replace itself on update, and never leak from one
// bot to another.
func TestMTProtoSessionStorageRoundTrip(t *testing.T) {
	ctx := context.Background()
	Get().Exec("DELETE FROM mtproto_sessions")

	a := MTProtoSessionStorage{BotID: 111}
	b := MTProtoSessionStorage{BotID: 222}

	if data, err := a.LoadSession(ctx); err != nil || data != nil {
		t.Fatalf("empty store: want (nil, nil) so gotd logs in, got (%q, %v)", data, err)
	}

	if err := a.StoreSession(ctx, []byte("first")); err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := a.StoreSession(ctx, []byte("second")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if data, err := a.LoadSession(ctx); err != nil || !bytes.Equal(data, []byte("second")) {
		t.Fatalf("want the latest session, got (%q, %v)", data, err)
	}

	if data, err := b.LoadSession(ctx); err != nil || data != nil {
		t.Fatalf("another bot must not see this session, got (%q, %v)", data, err)
	}
}
