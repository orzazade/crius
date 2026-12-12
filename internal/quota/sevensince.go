package quota

import (
	"math"
	"time"
)

// SevenChange is one Max login's 7-day share over a span: Now is its newest reading, Then the reading closest to the
// span's start. Reset: the window reset between the two, so Now-Then says nothing.
type SevenChange struct {
	Login, Name   string
	Now, Then     float64
	NowAt, ThenAt time.Time
	Reset         bool
}

// SevenSince gives each login's 7-day share now and at the reading closest to since, in r.Accounts order, from the
// samples Build and WithHosts keep. Only measurements count: a line that measured nothing may repeat another login's
// window (reduce).
func (r *Report) SevenSince(since time.Time) []SevenChange {
	var out []SevenChange
	for _, a := range r.Accounts {
		var newest, then *sample
		for _, s := range r.byLogin[a.Login] {
			if !s.measured() || s.ts.After(r.Now) {
				continue
			}
			if newest == nil || s.ts.After(newest.ts) {
				newest = &s
			}
			if then == nil || s.ts.Sub(since).Abs() < then.ts.Sub(since).Abs() {
				then = &s
			}
		}
		if newest == nil {
			continue
		}
		out = append(out, SevenChange{Login: a.Login, Name: a.Name, Now: newest.seven.Float64, NowAt: newest.ts,
			Then: then.seven.Float64, ThenAt: then.ts, Reset: newest.reset.Valid && then.reset.Valid &&
				math.Abs(float64(newest.reset.Int64-then.reset.Int64)) >= 3600})
	}
	return out
}
