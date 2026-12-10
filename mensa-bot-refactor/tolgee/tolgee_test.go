package tolgee

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCDN serves <tag>.json for the given languages and 404s everything else. Calling the
// returned func makes every further request fail with 500, to simulate an outage.
func fakeCDN(t *testing.T, langs map[string]string) (url string, breakIt func()) {
	t.Helper()
	broken := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		body, ok := langs[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".json")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() { broken = true }
}

func TestLoadFromCDNThenFallBackToDiskCache(t *testing.T) {
	url, breakCDN := fakeCDN(t, map[string]string{
		"it": `{"greeting":"Ciao {name}","nested":{"key":"annidato"}}`,
		"en": `{"greeting":"Hello {name}"}`,
	})
	t.Setenv("TOLGEE_CDN_URL", url)
	t.Setenv("TOLGEE_CACHE_PATH", filepath.Join(t.TempDir(), "sub", "cache.json"))

	if err := Load(); err != nil {
		t.Fatalf("Load from a healthy CDN: %v", err)
	}
	if got := T("greeting", "en", map[string]string{"name": "<b>Ann</b>"}); got != "Hello &lt;b&gt;Ann&lt;/b&gt;" {
		t.Errorf("T en = %q (named args must be substituted and HTML-escaped)", got)
	}
	if got := T("nested.key", "it"); got != "annidato" {
		t.Errorf("nested JSON was not flattened: %q", got)
	}
	if got := T("greeting", "fr", map[string]string{"name": "X"}); got != "Ciao X" {
		t.Errorf("a language the CDN does not serve must fall back to the base: %q", got)
	}
	if got := T("greeting", "en_US", map[string]string{"name": "X"}); got != "Hello X" {
		t.Errorf("a region suffix must fall back to its language: %q", got)
	}
	if got := T("missing.key", "it"); got != "missing.key" {
		t.Errorf("a missing key must render as itself: %q", got)
	}
	if got := Languages(); strings.Join(got, ",") != "en,it" {
		t.Errorf("Languages = %v, want [en it]", got)
	}
	if BaseLanguage() != "it" {
		t.Errorf("BaseLanguage = %q, want it", BaseLanguage())
	}

	// The CDN goes down: the next load must serve the cache written by the first one.
	breakCDN()
	if err := Load(); err != nil {
		t.Fatalf("Load with the CDN down and a warm cache: %v", err)
	}
	if got := T("greeting", "en", map[string]string{"name": "X"}); got != "Hello X" {
		t.Errorf("after an outage T en = %q, want the cached translation", got)
	}
}

func TestLoadFailsWithNoSourceAtAll(t *testing.T) {
	url, breakCDN := fakeCDN(t, nil)
	breakCDN()
	t.Setenv("TOLGEE_CDN_URL", url)
	t.Setenv("TOLGEE_CACHE_PATH", filepath.Join(t.TempDir(), "cache.json"))

	if err := Load(); err == nil {
		t.Fatal("Load must fail when neither the CDN nor the disk cache has anything")
	}
}
