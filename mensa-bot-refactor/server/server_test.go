package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The admin panel is mounted on the same server; a route conflict would panic in New.
func TestAdminPanelIsMounted(t *testing.T) {
	h := New().http.Handler
	for target, want := range map[string]int{
		"/admin":                  http.StatusMovedPermanently,
		"/admin/":                 http.StatusUnauthorized,
		"/admin/static/panel.css": http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		if rec.Code != want {
			t.Errorf("GET %s: status %d, want %d", target, rec.Code, want)
		}
	}
}
