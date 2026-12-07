package ingest

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/testutil"
)

// 12-07 05:09: "quota guard for quotes is blind: the Max 7d share is stale (work: last statusline line Mon 12-07 04:09".
// At night everything runs as T3 threads and headless runs: no statusline renders, and T3 logs a rate_limit_event only
// now and then, so no source measured any Max login for an hour. The usage endpoint gives each login's share with no
// session at all: ingest reads it for every Max row. Every id and value here is made up.

// usageNight: accounts max1 and max3; a T3 thread on max1 in quotes (pause_at 70) with requests every 5 min from 61 min
// ago to 1 min ago, its only event 70 min ago (or none: noEvent); a headless run of the work persona on no known
// account 9 min ago. No statusline line at all. It returns the case and the two logins.
func usageNight(t *testing.T, noEvent bool) (x *ic, l1, l3 string, d1, d3 string) {
	clock = func() time.Time { return qNow }
	t.Cleanup(func() { clock = time.Now })
	x = newIC(t, cfg{extra: axiProject + guardedProject})
	d1, d3 = filepath.Join(x.root, "cfg-max1"), filepath.Join(x.root, "cfg-max3")
	l1, l3 = x.signIn(d1, "u-fake-1"), x.signIn(d3, "u-fake-3")
	testutil.Write(t, filepath.Join(x.home, "accounts.toml"),
		"[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+d1+"\"]\n"+
			"[[account]]\nname = \"max3\"\nplan = \"max\"\ndirs = [\""+d3+"\"]\n")
	t3Settings(t, map[string]string{"i-max1": d1})
	var at []time.Time
	for m := 61; m >= 1; m -= 5 {
		at = append(at, qNow.Add(-time.Duration(m)*time.Minute))
	}
	x.session("work", sid(1), "/work/quotes", "", at...)
	x.hookRecord(sid(1), d1, "thread:fake-1")
	x.session("work", sid(2), "/work/other", "", qNow.Add(-9*time.Minute)) // a headless run: no hook record, no line
	events := t3Event(qNow.Add(-70*time.Minute), "i-max1", sid(1), "e-1", 0.96, qNow.Add(3*24*time.Hour))
	if noEvent {
		events = ""
	}
	testutil.Write(t, filepath.Join(t3Logs(t), "events.thread-fake.log"), events)
	return x, l1, l3, d1, d3
}

// stubUsage makes ingest read each folder's shares from reads (an error for a folder not in it).
func stubUsage(t *testing.T, reads map[string]quota.MaxRead, fail map[string]error) {
	old := ReadMaxUsage
	ReadMaxUsage = func(dir, _ string, _ time.Time) (quota.MaxRead, error) {
		if err, ok := fail[dir]; ok {
			return quota.MaxRead{}, err
		}
		if m, ok := reads[dir]; ok {
			return m, nil
		}
		return quota.MaxRead{}, errors.New("no sign-in in the keychain")
	}
	t.Cleanup(func() { ReadMaxUsage = old })
}

func fresh(seven float64) quota.MaxRead {
	return quota.MaxRead{SevenPct: seven, SevenReset: qNow.Add(3 * 24 * time.Hour).Truncate(time.Second)}
}

// Red first: an hour of T3-only work with no statusline is measured by the usage read, for the right login, and the
// guard is not blind.
func TestAnHourOfT3WorkWithNoStatuslineIsMeasuredByTheUsageRead(t *testing.T) {
	for _, c := range []struct {
		name    string
		noEvent bool
	}{
		{"one old T3 event", false}, // 05:09: work's newest line (a T3 sample) 1 h old, a headless run since
		{"no T3 event at all", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x, l1, l3, d1, d3 := usageNight(t, c.noEvent)
			stubUsage(t, map[string]quota.MaxRead{d1: fresh(97), d3: fresh(45)}, nil)
			x.run()
			if b := grepAlerts(x.alerts(), "is blind"); len(b) != 0 {
				t.Fatalf("want no blind NEED with every Max login read now, got %q", b)
			}
			if s := grepAlerts(x.alerts(), "quota/max STALE"); len(s) != 0 {
				t.Fatalf("want no STALE alert, got %q", s)
			}
			rep := x.report()
			if len(rep.Stale) != 0 {
				t.Fatalf("Stale = %q, want none", rep.Stale)
			}
			if m := measured(rep, l1); m != "max1 97% at "+iso(qNow) {
				t.Errorf("max1 = %s, want 97%% measured now", m)
			}
			if m := measured(rep, l3); m != "max3 45% at "+iso(qNow) {
				t.Errorf("max3 = %s, want 45%% measured now", m)
			}
			// A usage read is one login's figure only, never part of this Mac's mixed figures (review P2).
			want := qNow.Add(-70 * time.Minute)
			if c.noEvent {
				want = time.Time{}
			}
			if !rep.LastSample.Equal(want) {
				t.Errorf("LastSample %v, want %v", rep.LastSample, want)
			}
			if rows := x.q("select login, seven_day_pct, sample_kind, host from quota where sample_kind = ? order by seven_day_pct",
				quota.UsageKind); len(rows) != 2 || rows[0][0] != l3 || rows[1][0] != l1 || rows[1][3] != "mac" {
				t.Errorf("usage rows = %q, want one per login, filed as this Mac's", rows)
			}
		})
	}
}

// Positive controls: the guard still says it is blind when no source has a recent reading.
func TestTheGuardIsStillBlindWhenNoReadIsRecent(t *testing.T) {
	t.Run("no usage read", func(t *testing.T) {
		x, _, _, _, _ := usageNight(t, false)
		x.run()
		b := grepAlerts(x.alerts(), " NEED crius:ingest -> crius:lead — quota guard for quotes is blind")
		if len(b) != 1 || !strings.Contains(b[0], "work: last statusline line") {
			t.Fatalf("want one blind NEED naming work's old line, got %q", x.alerts())
		}
	})
	// The headless run may be on max3: one login read is not enough.
	t.Run("one login not read", func(t *testing.T) {
		x, _, _, d1, d3 := usageNight(t, false)
		stubUsage(t, map[string]quota.MaxRead{d1: fresh(97)}, map[string]error{d3: errors.New("sign-in expired Mon 10-16 11:00")})
		st := x.run()
		if b := grepAlerts(x.alerts(), "quota guard for quotes is blind"); len(b) != 1 {
			t.Fatalf("want one blind NEED, got %q", x.alerts())
		}
		if w := grepAlerts(st.Warnings, "Max usage of max3 not read: sign-in expired Mon 10-16 11:00"); len(w) != 1 {
			t.Errorf("want a warning naming max3 and why, got %q", st.Warnings)
		}
	})
	// A T3 thread ran an hour with no event read and every read failed.
	t.Run("T3 thread, every read failed", func(t *testing.T) {
		x, _, _, _, _ := usageNight(t, true)
		stubUsage(t, nil, nil)
		x.run()
		if b := grepAlerts(x.alerts(), "quota guard for quotes is blind"); len(b) != 1 {
			t.Fatalf("want one blind NEED, got %q", x.alerts())
		}
	})
	// An old usage read is no reading.
	t.Run("usage read an hour ago", func(t *testing.T) {
		x, _, _, d1, d3 := usageNight(t, false)
		clock = func() time.Time { return qNow.Add(-61 * time.Minute) }
		stubUsage(t, map[string]quota.MaxRead{d1: fresh(97), d3: fresh(45)}, nil)
		x.run()
		clock = func() time.Time { return qNow }
		ReadMaxUsage = nil
		x.run()
		if b := grepAlerts(x.alerts(), "quota guard for quotes is blind"); len(b) != 1 {
			t.Fatalf("want one blind NEED, got %q", x.alerts())
		}
	})
}

// A Max row signed into no login is read by nothing: a session on no known login may be on it (review P2).
func TestAMaxRowWithNoLoginLeavesTheGuardBlind(t *testing.T) {
	x, _, _, d1, d3 := usageNight(t, false)
	none := filepath.Join(x.root, "cfg-max2")
	testutil.Write(t, filepath.Join(none, "settings.json"), "{}")
	testutil.Write(t, filepath.Join(x.home, "accounts.toml"),
		"[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+d1+"\"]\n"+
			"[[account]]\nname = \"max2\"\nplan = \"max\"\ndirs = [\""+none+"\"]\n"+
			"[[account]]\nname = \"max3\"\nplan = \"max\"\ndirs = [\""+d3+"\"]\n")
	stubUsage(t, map[string]quota.MaxRead{d1: fresh(97), d3: fresh(45)}, nil)
	x.run()
	if b := grepAlerts(x.alerts(), "quota guard for quotes is blind"); len(b) != 1 {
		t.Fatalf("want one blind NEED, got %q", x.alerts())
	}
}

// A Max line that names no login may be any login's: a usage read of one login does not cover it (review P2).
func TestALineOfNoLoginIsCoveredOnlyWhenEveryLoginIsRead(t *testing.T) {
	for _, c := range []struct {
		name  string
		stale bool
	}{{"max3 not read", true}, {"both read", false}} {
		t.Run(c.name, func(t *testing.T) {
			x, _, _, d1, d3 := usageNight(t, false)
			var at []time.Time
			for m := 61; m >= 1; m -= 5 {
				at = append(at, qNow.Add(-time.Duration(m)*time.Minute))
			}
			x.session("work", "tab-5", "/work/quotes", "", at...)
			old := sampleAt("tab-5", qNow.Add(-61*time.Minute), 50, qNow.Add(3*24*time.Hour))
			old.Persona = "work"
			x.session("work", "work-tab", "/work/axi", "", qNow.Add(-6*time.Minute))
			x.spool(old, quota.Line{TS: iso(qNow.Add(-5 * time.Minute)), Kind: "heartbeat", Session: "work-tab", Persona: "work"})
			reads := map[string]quota.MaxRead{d1: fresh(97), d3: fresh(45)}
			if c.stale {
				delete(reads, d3)
			}
			stubUsage(t, reads, nil)
			x.run()
			s := grepAlerts(x.alerts(), "quota/max STALE")
			if got := len(grepAlerts(s, "(max account: newest current-epoch sample")) == 1; got != c.stale {
				t.Fatalf("want STALE of the no-login line %v, got %q", c.stale, x.alerts())
			}
		})
	}
}

// A heartbeat repeats an old reading: it measures no request, so it does not cover T3 threads the reader saw nothing of
// (round 2 review).
func TestAHeartbeatDoesNotCoverAQuietT3Thread(t *testing.T) {
	x, l1, _, d1, _ := usageNight(t, true)
	x.session("work", "tab-h", "/work/axi", "", qNow.Add(-3*time.Minute))
	hb := sampleAt("tab-h", qNow.Add(-2*time.Minute), 90, qNow.Add(3*24*time.Hour))
	hb.Kind, hb.Persona, hb.Login, hb.Dir = "heartbeat", "work", l1, d1
	x.spool(hb)
	x.run()
	if s := grepAlerts(grepAlerts(x.alerts(), "quota/max STALE"), "max account max1: T3 sessions ran from"); len(s) != 1 {
		t.Fatalf("want max1's T3 STALE despite the heartbeat, got %q", x.alerts())
	}
}

// The week's coverage is this Mac's own lines: a usage read covers no request of it (round 2 review).
func TestAUsageReadCoversNoRequestOfTheWeek(t *testing.T) {
	x, l1, _, d1, d3 := usageNight(t, true)
	reset := qNow.Add(3 * 24 * time.Hour)
	line := sampleAt("tab-w", qNow.Add(-120*time.Minute), 50, reset)
	line.Persona, line.Login, line.Dir = "work", l1, d1
	x.session("work", "tab-w", "/work/axi", "", qNow.Add(-121*time.Minute), qNow.Add(-10*time.Minute))
	x.spool(line)
	stubUsage(t, map[string]quota.MaxRead{d1: fresh(97), d3: fresh(45)}, nil)
	x.run()
	db, err := store.Open(x.home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p, err := QuotaProjects(x.home)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := quota.Spent(db, p, qNow.Add(-3*time.Hour), qNow.Add(time.Minute), reset.Unix()-60, reset.Unix()+60)
	if err != nil {
		t.Fatal(err)
	}
	if sp.MaxUSD == 0 || sp.Uncovered == 0 {
		t.Fatalf("Max $%v, uncovered $%v: want the request 110 min after the line uncovered", sp.MaxUSD, sp.Uncovered)
	}
}
