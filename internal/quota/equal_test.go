package quota

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Owner 12-05 ("rewrite quota rules smarter since 2 accounts exist"): max1 and max3 are equal. Of the Max accounts under
// 95%, the one whose week resets soonest takes the session, so no quota is lost at a reset; max1 is no reserve. Here
// max1 resets sooner and is under 95%, so it is picked although max3 has more room; asked by name, it is given.
func TestPickTreatsMax1AndMax3Alike(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, ".claude-work", "projects")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	folder := func(name, id string) string {
		d := filepath.Join(root, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"`+id+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(work, filepath.Join(d, "projects")); err != nil {
			t.Fatal(err)
		}
		return d
	}
	wm, m3 := folder(".claude-work-max", "acct-1"), folder(".claude-work-max3", "acct-3")
	l1, _ := LoginOf(wm)
	l3, _ := LoginOf(m3)
	as := &Accounts{Rows: []Acct{
		{Name: "max1", Plan: "max", Login: l1, Dirs: []string{wm}},
		{Name: "max3", Plan: "max", Login: l3, Dirs: []string{m3}},
	}}
	now := time.Now()
	use := func(login string, seven float64, in time.Duration) AcctUse {
		return AcctUse{Login: login, SevenPct: seven, FivePct: 10, SevenAt: now.Add(-time.Minute),
			FiveAt: now.Add(-time.Minute), Reset: now.Add(in), FiveReset: now.Add(time.Hour), FiveKnown: true}
	}
	r := func(one float64, in1 time.Duration, three float64, in3 time.Duration) *Report {
		return &Report{Now: now, Accounts: []AcctUse{use(l1, one, in1), use(l3, three, in3)}}
	}
	for _, c := range []struct {
		name, want string
		r          *Report
		pick, dir  string
		err        string
	}{
		{"max1 resets sooner, max3 has more room", "max", r(43, 24*time.Hour, 5, 6*24*time.Hour), "max1", wm, ""},
		{"max3 resets sooner", "max", r(43, 4*24*time.Hour, 60, 24*time.Hour), "max3", m3, ""},
		{"max3 at 96%, max1 under", "max", r(43, 4*24*time.Hour, 96, time.Hour), "max1", wm, ""},
		{"max1 by name while max3 has room", "max1", r(43, 4*24*time.Hour, 20, time.Hour), "max1", wm, ""},
		{"both at the limit", "max", r(95, 4*24*time.Hour, 96, time.Hour), "", "", "every Max account is at its limit"},
	} {
		name, dir, why, err := Pick(c.r, as, work, c.want, 0)
		switch {
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: err %v, want %q", c.name, err, c.err)
		case c.err == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case name != c.pick || dir != c.dir:
			t.Errorf("%s: picked %q %q (%s), want %q %q", c.name, name, dir, why, c.pick, c.dir)
		case strings.Contains(why, "held"):
			t.Errorf("%s: why %q still holds an account back", c.name, why)
		}
	}
}
