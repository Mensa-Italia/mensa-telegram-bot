package trends

import (
	"testing"
	"time"
)

func TestDayUsesItalianTime(t *testing.T) {
	// 23:30 UTC on 31 Dec is already 1 Jan in Rome.
	got := Day(time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC))
	if got.Format("2006-01-02") != "2027-01-01" {
		t.Fatalf("got %s", got)
	}
}
