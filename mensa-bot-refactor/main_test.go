package main

import "testing"

// Once allowed_updates is set, Telegram stops sending every type missing from it: forgetting
// one silently disables its handler.
func TestAllowedUpdatesCoverEveryHandler(t *testing.T) {
	have := map[string]bool{}
	for _, u := range allowedUpdates {
		have[u] = true
	}
	for _, want := range []string{"message", "callback_query", "chat_join_request", "my_chat_member", "chat_member"} {
		if !have[want] {
			t.Errorf("allowedUpdates is missing %q", want)
		}
	}
}
