package web

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"strings"
	"time"
)

// Chart is one single-series line chart, rendered server-side as SVG (no chart library, no
// inline script: the CSP stays 'self'). panel.js adds the crosshair and tooltip, reading the
// points from data-points.
//
// Marks follow the dataviz spec: 2px round line, ~10% area wash, an end dot (r 4) with a
// 2px surface ring, hairline solid gridlines, the end value as the one direct label, text in
// text colors (never the series color). One series, so no legend: the title names it.
type Chart struct {
	Title  string
	Unit   string // tooltip suffix, e.g. "members"
	Points []ChartPoint
}

// ChartPoint is one day's value.
type ChartPoint struct {
	Day   time.Time
	Value int64
}

const (
	// The viewBox matches the card's rendered width (two columns), so 1 unit is about 1px
	// and the 2px line and 11px ticks render at their real size.
	chartW     = 520.0
	chartH     = 190.0
	padLeft    = 40.0
	padRight   = 48.0 // room for the end label
	padTop     = 12.0
	padBottom  = 26.0
	plotW      = chartW - padLeft - padRight
	plotH      = chartH - padTop - padBottom
	yTickCount = 4
)

// Last is the latest value.
func (c Chart) Last() int64 {
	if len(c.Points) == 0 {
		return 0
	}
	return c.Points[len(c.Points)-1].Value
}

// Delta is the change over the shown range, e.g. "+12" or "−3" ("" when flat or too short).
func (c Chart) Delta() string {
	if len(c.Points) < 2 {
		return ""
	}
	d := c.Last() - c.Points[0].Value
	switch {
	case d > 0:
		return fmt.Sprintf("+%d", d)
	case d < 0:
		return fmt.Sprintf("−%d", -d)
	}
	return "±0"
}

// SVG renders the chart. With fewer than two points there is no line to draw; the caller
// shows a note instead.
func (c Chart) SVG() template.HTML {
	if len(c.Points) < 2 {
		return ""
	}
	maxV := int64(0)
	for _, p := range c.Points {
		if p.Value > maxV {
			maxV = p.Value
		}
	}
	top, step := niceScale(maxV, yTickCount)

	first, last := c.Points[0].Day, c.Points[len(c.Points)-1].Day
	span := last.Sub(first).Hours()
	x := func(t time.Time) float64 { return padLeft + t.Sub(first).Hours()/span*plotW }
	y := func(v int64) float64 { return padTop + plotH - float64(v)/float64(top)*plotH }

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %.0f %.0f" role="img" aria-label="%s: %d, change %s over the period">`,
		chartW, chartH, template.HTMLEscapeString(c.Title), c.Last(), c.Delta())

	// Gridlines + y ticks.
	for v := int64(0); v <= top; v += step {
		yy := y(v)
		fmt.Fprintf(&b, `<line class="grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, padLeft, padLeft+plotW, yy, yy)
		fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%.1f" text-anchor="end" dominant-baseline="middle">%s</text>`, padLeft-8, yy, compact(v))
	}

	// X labels: first, last, and the middle when there is room.
	labels := []time.Time{first, last}
	if len(c.Points) >= 5 {
		labels = append(labels, c.Points[len(c.Points)/2].Day)
	}
	for i, t := range labels {
		anchor := "middle"
		switch i {
		case 0:
			anchor = "start"
		case 1:
			anchor = "end"
		}
		fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%.1f" text-anchor="%s">%s</text>`, x(t), chartH-6, anchor, t.Format("2 Jan"))
	}

	// Area wash, then the line on top.
	var line strings.Builder
	for i, p := range c.Points {
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&line, "%s%.1f,%.1f ", cmd, x(p.Day), y(p.Value))
	}
	fmt.Fprintf(&b, `<path class="area" d="%sL%.1f,%.1f L%.1f,%.1f Z"/>`, line.String(), x(last), y(0), x(first), y(0))
	fmt.Fprintf(&b, `<path class="line" d="%s"/>`, strings.TrimSpace(line.String()))

	// End dot with surface ring, and the end value as the direct label.
	ex, ey := x(last), y(c.Last())
	fmt.Fprintf(&b, `<circle class="dot" cx="%.1f" cy="%.1f" r="4"/>`, ex, ey)
	fmt.Fprintf(&b, `<text class="endlabel" x="%.1f" y="%.1f" dominant-baseline="middle">%d</text>`, ex+10, ey, c.Last())

	// Hover layer, filled in by panel.js.
	fmt.Fprintf(&b, `<line class="crosshair" x1="0" x2="0" y1="%.1f" y2="%.1f" visibility="hidden"/>`, padTop, padTop+plotH)
	fmt.Fprintf(&b, `<circle class="hoverdot" r="4" visibility="hidden"/>`)
	fmt.Fprintf(&b, `<rect class="hit" x="%.1f" y="%.1f" width="%.1f" height="%.1f"/>`, padLeft-6, padTop, plotW+12, plotH)
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// DataPoints is the JSON panel.js reads for the tooltip: [x, y, label, value] in viewBox units.
func (c Chart) DataPoints() string {
	if len(c.Points) < 2 {
		return "[]"
	}
	maxV := int64(0)
	for _, p := range c.Points {
		if p.Value > maxV {
			maxV = p.Value
		}
	}
	top, _ := niceScale(maxV, yTickCount)
	first, last := c.Points[0].Day, c.Points[len(c.Points)-1].Day
	span := last.Sub(first).Hours()
	out := make([][4]any, 0, len(c.Points))
	for _, p := range c.Points {
		out = append(out, [4]any{
			math.Round((padLeft+p.Day.Sub(first).Hours()/span*plotW)*10) / 10,
			math.Round((padTop+plotH-float64(p.Value)/float64(top)*plotH)*10) / 10,
			p.Day.Format("Mon 2 Jan 2006"),
			p.Value,
		})
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

// niceScale returns an axis top >= max and a round step, with about n steps.
func niceScale(max int64, n int) (top, step int64) {
	if max <= 0 {
		return int64(n), 1
	}
	raw := float64(max) / float64(n)
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	var nice float64
	switch f := raw / mag; {
	case f <= 1:
		nice = 1
	case f <= 2:
		nice = 2
	case f <= 2.5:
		nice = 2.5
	case f <= 5:
		nice = 5
	default:
		nice = 10
	}
	step = int64(math.Max(1, nice*mag))
	top = int64(math.Ceil(float64(max)/float64(step))) * step
	return top, step
}

// compact formats an axis tick: full under 10,000, then 10K style.
func compact(v int64) string {
	if v >= 10000 {
		return fmt.Sprintf("%dK", v/1000)
	}
	if v >= 1000 {
		return fmt.Sprintf("%d,%03d", v/1000, v%1000)
	}
	return fmt.Sprint(v)
}
