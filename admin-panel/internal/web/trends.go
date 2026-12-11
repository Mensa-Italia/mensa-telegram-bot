package web

import (
	"net/http"
	"strconv"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/trends"
)

type trendsPage struct {
	Days   int
	Ranges []int
	Since  string // first day with data, if any
	Points []trends.Point
	Charts []Chart
	Enough bool
}

var trendRanges = []int{30, 90, 365}

func (s *Server) trendsPage(w http.ResponseWriter, r *http.Request, _ int64) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	valid := false
	for _, d := range trendRanges {
		valid = valid || d == days
	}
	if !valid {
		days = 90
	}
	pts, err := trends.History(r.Context(), s.pool(), s.Now(), days)
	if err != nil {
		s.fail(w, "reading the history", err)
		return
	}
	p := trendsPage{Days: days, Ranges: trendRanges, Points: pts, Enough: len(pts) >= 2}
	if len(pts) > 0 {
		p.Since = pts[0].Day.Format("2 January 2006")
	}
	series := func(title, unit string, get func(trends.Point) int64) Chart {
		c := Chart{Title: title, Unit: unit}
		for _, pt := range pts {
			c.Points = append(c.Points, ChartPoint{Day: pt.Day, Value: get(pt)})
		}
		return c
	}
	p.Charts = []Chart{
		series("Active members", "members", func(p trends.Point) int64 { return p.Members }),
		series("International members", "members", func(p trends.Point) int64 { return p.International }),
		series("Groups with the bot", "groups", func(p trends.Point) int64 { return p.ActiveGroups }),
		series("Waiting join requests", "requests", func(p trends.Point) int64 { return p.PendingJoins }),
		series("Owed removals", "removals", func(p trends.Point) int64 { return p.Removals }),
	}
	s.render(w, http.StatusOK, "trends.html", p)
}
