package quota

import (
	"testing"
	"time"
)

// The pace alarm's forecast (owner 12-05). Review of it: a full account takes no more work, so its old pace must not be
// counted again; with max3 at 96% resetting in 30h and max1 at 40% one day into its week, max1 alone lasts 33h, past
// max3's fresh week, so no alarm.
func TestAllOutForecast(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	as := &Accounts{Rows: []Acct{{Name: "max1", Plan: "max", Login: "l1"}, {Name: "max3", Plan: "max", Login: "l3"},
		{Name: "ent", Plan: "enterprise", Login: "le"}, {Name: "max4", Plan: "max"}}} // max4: not signed in
	use := func(login string, seven float64, in time.Duration) AcctUse {
		return AcctUse{Login: login, SevenPct: seven, Reset: now.Add(in)}
	}
	r := func(us ...AcctUse) *Report { return &Report{Now: now, Accounts: us} }
	for _, c := range []struct {
		name      string
		r         *Report
		ok, alarm bool
	}{
		{"a full account's pace is not counted", r(use("l1", 40, 6*24*time.Hour), use("l3", 96, 30*time.Hour)), true, false},
		{"live 12-05: max3 resets in 2h", r(use("l1", 43, 108*time.Hour), use("l3", 96, 2*time.Hour)), true, false},
		{"both run out before the next reset", r(use("l1", 80, 48*time.Hour), use("l3", 60, 60*time.Hour)), true, true},
		{"room lasts past the next reset", r(use("l1", 30, 48*time.Hour), use("l3", 20, 60*time.Hour)), true, false},
		{"no use yet", r(use("l1", 0, 48*time.Hour), use("l3", 0, 60*time.Hour)), true, false},
		{"an account not measured: no forecast", r(use("l1", 80, 48*time.Hour)), false, false},
		{"an account whose week ended: no forecast", r(use("l1", 80, 48*time.Hour),
			AcctUse{Login: "l3", SevenPct: 90, Ended: now.Add(-time.Hour)}), false, false},
	} {
		out, next, _, ok := c.r.AllOut(as)
		alarm := ok && out.After(now) && out.Before(next)
		if ok != c.ok || alarm != c.alarm {
			t.Errorf("%s: ok %v alarm %v (out %v, next %v), want ok %v alarm %v", c.name, ok, alarm, out, next, c.ok, c.alarm)
		}
	}
	// Both at the limit: out is now (the 95% NEED's news, not the alarm's).
	if out, _, _, ok := r(use("l1", 95, 48*time.Hour), use("l3", 99, 60*time.Hour)).AllOut(as); !ok || !out.Equal(now) {
		t.Errorf("both full: out %v ok %v, want now", out, ok)
	}
}
