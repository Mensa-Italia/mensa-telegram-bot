package web

import (
	"strings"
	"testing"
	"time"
)

func TestNiceScale(t *testing.T) {
	for _, tc := range []struct{ max, top, step int64 }{
		{0, 4, 1}, {3, 3, 1}, {179, 200, 50}, {640, 800, 200}, {1843, 2000, 500}, {12, 15, 5},
	} {
		top, step := niceScale(tc.max, 4)
		if top != tc.top || step != tc.step {
			t.Errorf("niceScale(%d) = %d/%d, want %d/%d", tc.max, top, step, tc.top, tc.step)
		}
		if top < tc.max {
			t.Errorf("top %d below max %d", top, tc.max)
		}
	}
}

func TestChart(t *testing.T) {
	d := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c := Chart{Title: "Members <x>", Points: []ChartPoint{{d, 100}, {d.AddDate(0, 0, 1), 90}, {d.AddDate(0, 0, 2), 112}}}
	svg := string(c.SVG())
	for _, want := range []string{`class="line"`, `class="area"`, `class="dot"`, `>112</text>`, "Members &lt;x&gt;", "1 Dec", "3 Dec"} {
		if !strings.Contains(svg, want) {
			t.Errorf("svg missing %q", want)
		}
	}
	if c.Delta() != "+12" || c.Last() != 112 {
		t.Errorf("delta %s last %d", c.Delta(), c.Last())
	}
	if !strings.Contains(c.DataPoints(), `"Tue 1 Dec 2026",100`) {
		t.Errorf("points %s", c.DataPoints())
	}
	if (Chart{Points: c.Points[:1]}).SVG() != "" {
		t.Error("a single point must not draw a line")
	}
	if compact(1500) != "1,500" || compact(25000) != "25K" || compact(80) != "80" {
		t.Error("compact")
	}
}
