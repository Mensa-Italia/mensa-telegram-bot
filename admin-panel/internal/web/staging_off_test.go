//go:build !staging

package web

import (
	"strings"
	"testing"
)

// The production build has no Mock Mensa page: not the routes, not the nav link, not the
// STAGING badge.
func TestProductionBuildHasNoMockPage(t *testing.T) {
	if IsStagingBuild {
		t.Fatal("the default build must not be a staging build")
	}
	e := newEnv(t)
	c := e.signIn()

	if rec := e.do("GET", "/admin/mock", nil, c); rec.Code != 404 {
		t.Fatalf("GET /admin/mock: want 404, got %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/mock/members/12345/expired", nil, c); rec.Code != 404 {
		t.Fatalf("POST expire: want 404, got %d", rec.Code)
	}
	page := e.do("GET", "/admin/", nil, c).Body.String()
	if strings.Contains(page, "STAGING") || strings.Contains(page, "/admin/mock") {
		t.Fatal("the production nav must not show the staging badge or the mock link")
	}
}
