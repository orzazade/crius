package quota

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// AllOut is the pace alarm's forecast (owner 12-05): when, at this pace, every Max account of as that is signed in
// reaches Limit, and next, the soonest reset of those accounts. out before next means all work stops until next. An
// account's pace is its week's average, its share over the time its week has run, at least a day (a share early
// in a week is no pace yet). The room of the accounts under Limit (Limit less each share) is spent at their paces
// summed; an account at Limit takes no more work, so its pace is left out. out is now when every account is at Limit
// already, and zero when there is no pace (never, or over a year away). ok is false when an account's week is not known
// (never measured, or its newest reading is from an earlier week): the forecast then says nothing, and the stale and
// blind checks say why. parts is "max1 7d 43%" per account.
func (r *Report) AllOut(as *Accounts) (out, next time.Time, parts []string, ok bool) {
	var room, perHour float64
	for _, a := range as.Rows {
		if a.Plan != "max" || a.Login == "" {
			continue
		}
		var u *AcctUse
		for i := range r.Accounts {
			if r.Accounts[i].Login == a.Login {
				u = &r.Accounts[i]
			}
		}
		if u == nil || !u.Ended.IsZero() || u.Reset.IsZero() || !u.Reset.After(r.Now) {
			return time.Time{}, time.Time{}, nil, false
		}
		if next.IsZero() || u.Reset.Before(next) {
			next = u.Reset
		}
		parts = append(parts, fmt.Sprintf("%s 7d %.0f%%", a.Name, math.Floor(u.SevenPct)))
		if u.SevenPct >= Limit {
			continue // full: it takes no more work, so its pace is not counted again (review 12-05)
		}
		room += Limit - u.SevenPct
		perHour += u.SevenPct / max(r.Now.Sub(u.Reset.Add(-week)), 24*time.Hour).Hours()
	}
	switch {
	case next.IsZero():
		return time.Time{}, time.Time{}, nil, false
	case room <= 0: // every account at its limit already
		return r.Now, next, parts, true
	case perHour <= 0:
		return time.Time{}, next, parts, true
	}
	if h := room / perHour; h < 366*24 { // a longer wait would overflow a Duration at a tiny pace
		return r.Now.Add(time.Duration(h * float64(time.Hour))), next, parts, true
	}
	return time.Time{}, next, parts, true
}

// AllOutText is the pace alarm, one NEED to Crius (owner 12-05: "if both would run out before the next reset, night
// work pauses first and you get one alert").
func AllOutText(out, next time.Time, parts []string) string {
	return fmt.Sprintf("quota pace alarm: at this pace every Max account reaches %d%% ~%s, before the next reset %s (%s); "+
		"night work pauses first: start no night build until a reset, then slow the top burner; %s", Limit, when(out),
		when(next), strings.Join(parts, ", "), MaxOnly)
}
