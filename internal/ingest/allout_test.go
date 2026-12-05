package ingest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/testutil"
)

// Owner 12-05: a pace alarm. When, at this pace, every Max account reaches 95% before the next reset of any of them,
// Crius hears once per week (one NEED, the way the 95% NEED goes), and the line says night work pauses first. An
// account that resets before the others run out gives a fresh week, so that is no alarm (live 12-05: max3 at 96%
// resets at 14:00 while max1 at 43% has days of room).
func TestQuotaPaceAlarmWhenEveryAccountRunsOutBeforeTheNextReset(t *testing.T) {
	alarm := func(x *ic) []string { return grepAlerts(x.alerts(), "pace alarm") }
	setup := func(one, three float64, r1, r3 time.Time) *ic {
		x := quotaCase(t)
		d1, d3 := filepath.Join(x.home, "cfg1"), filepath.Join(x.home, "cfg3")
		l1, l3 := x.signIn(d1, "u-1"), x.signIn(d3, "u-3")
		for _, d := range []string{d1, d3} {
			if err := os.Symlink(x.work, filepath.Join(d, "projects")); err != nil {
				t.Fatal(err)
			}
		}
		testutil.Write(t, filepath.Join(x.home, "accounts.toml"), "[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+
			d1+"\"]\n[[account]]\nname = \"max3\"\nplan = \"max\"\ndirs = [\""+d3+"\"]\n")
		on := func(l quota.Line, login, dir string) quota.Line {
			l.Login, l.Dir, l.Persona = login, dir, "work"
			return l
		}
		s1, s3 := "aaaaaaaa-0000-0000-0000-000000000001", "bbbbbbbb-0000-0000-0000-000000000003"
		x.session("work", s1, "/work/axi", "[crius account=max project=axi role=lead]", qNow.Add(-3*time.Minute))
		x.session("work", s3, "/work/axi", "[crius account=max project=axi role=qa1]", qNow.Add(-4*time.Minute))
		x.spool(on(sampleAt(s1, qNow.Add(-2*time.Minute), one, r1), l1, d1),
			on(sampleAt(s3, qNow.Add(-2*time.Minute), three, r3), l3, d3))
		return x
	}
	// Live 12-05 shape: max1 43% on day 3 (resets in 4.5 days), max3 96% resetting in 2 hours. No alarm.
	x := setup(43, 96, qNow.Add(108*time.Hour), qNow.Add(2*time.Hour))
	x.run()
	if a := alarm(x); len(a) != 0 {
		t.Fatalf("max3 resets in 2 hours with a fresh week: want no pace alarm, got %q", a)
	}
	// max1 80% after 5 days (16%/day), max3 60% after 4.5 days (13%/day): 50 points of room at 29%/day run out in 41
	// hours, before the next reset (max1, in 48 hours). One NEED, however many runs.
	y := setup(80, 60, qNow.Add(48*time.Hour), qNow.Add(60*time.Hour))
	y.run()
	y.run()
	a := alarm(y)
	if len(a) != 1 {
		t.Fatalf("want one pace alarm, got %q (all: %q)", a, y.alerts())
	}
	for _, w := range []string{" NEED crius:ingest -> crius:lead — ", "every Max account reaches 95%", "max1 7d 80%", "max3 7d 60%",
		"night work pauses first"} {
		if !strings.Contains(a[0], w) {
			t.Errorf("pace alarm %q lacks %q", a[0], w)
		}
	}
}
