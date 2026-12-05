package ingest

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/testutil"
)

// 12-05 22:28: "quota/max STALE: ... (max1: newest current-epoch sample 21:27)" was false. T3 logs a Claude Code
// rate_limit_event only now and then (no event 21:27-22:29), so a quiet stretch of a T3 thread read as a broken sampler.
// For T3 sessions the alert says only what is wrong: events read but not filed, or T3 sessions running 45+ min with no
// event read at all (the reader is broken). Every id and value here is made up.

// t3Night: one T3 thread on max1 (work, hook record in T3) with requests every 5 min from 61 min ago to 1 min ago, and
// the provider log lines given (built by the caller with t3Event). It returns the case and max1's folder.
func t3Night(t *testing.T, events func(reset time.Time) string) *ic {
	x := quotaCase(t)
	d1 := filepath.Join(x.root, "cfg-max1")
	x.signIn(d1, "u-fake-1")
	testutil.Write(t, filepath.Join(x.home, "accounts.toml"), "[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+d1+"\"]\n")
	t3Settings(t, map[string]string{"i-max1": d1})
	var at []time.Time
	for m := 61; m >= 1; m -= 5 {
		at = append(at, qNow.Add(-time.Duration(m)*time.Minute))
	}
	x.session("work", sid(1), "/work/axi", "", at...)
	x.hookRecord(sid(1), d1, "thread:fake-1")
	// The work persona's statusline runs in a tab (an enterprise one on axi, no rate limits): its sampler is alive.
	x.session("work", "work-tab", "/work/axi", "", qNow.Add(-6*time.Minute))
	x.spool(quota.Line{TS: iso(qNow.Add(-5 * time.Minute)), Kind: "heartbeat", Session: "work-tab", Persona: "work"})
	testutil.Write(t, filepath.Join(t3Logs(t), "events.thread-fake.log"), events(qNow.Add(3*24*time.Hour)))
	return x
}

// Red first (12-05 22:28): the event at 21:27 was filed and none came since, while the thread kept working. Nothing was
// read and left unfiled, and the reader reads events: no STALE.
func TestAQuietT3StretchIsNotStale(t *testing.T) {
	x := t3Night(t, func(reset time.Time) string {
		return t3Event(qNow.Add(-61*time.Minute), "i-max1", sid(1), "e-1", 0.76, reset)
	})
	x.run()
	if a := grepAlerts(x.alerts(), "quota/max STALE"); len(a) != 0 {
		t.Errorf("want no STALE alert for a quiet T3 stretch, got %q", a)
	}
	if rep := x.report(); len(rep.Stale) != 0 {
		t.Errorf("Stale = %q, want none", rep.Stale)
	}
}

// Events read after the newest filed sample but skipped (here: the line's T3 instance is not in T3's settings) are a
// sampler that is not filing: STALE, naming T3 and why.
func TestT3EventsReadButNotFiledAreStale(t *testing.T) {
	for _, c := range []struct {
		name  string
		first string // the instance of the 61 min old event: i-max1 is filed, i-gone is skipped
	}{
		{"after a filed one", "i-max1"},
		{"none ever filed", "i-gone"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := t3Night(t, func(reset time.Time) string {
				return t3Event(qNow.Add(-61*time.Minute), c.first, sid(1), "e-1", 0.76, reset) +
					t3Event(qNow.Add(-10*time.Minute), "i-gone", sid(1), "e-2", 0.77, reset)
			})
			x.run()
			a := grepAlerts(x.alerts(), "quota/max STALE")
			if len(a) != 1 || !strings.Contains(a[0], "max account max1: T3 rate_limit_events read after the newest sample") ||
				!strings.Contains(a[0], "not filed (T3 provider instance not in T3's settings)") {
				t.Fatalf("want one STALE alert naming max1's unfiled T3 event and why, got %q", x.alerts())
			}
			if rep := x.report(); rep.Status != "partial" || len(rep.Stale) != 1 {
				t.Errorf("status %s, Stale %q: want partial with max1 stale", rep.Status, rep.Stale)
			}
		})
	}
}

// T3 threads on max1 ran requests for 61 min and the reader read no rate_limit_event at all: the reader is broken.
func TestT3SessionsWithNoEventReadAreStale(t *testing.T) {
	x := t3Night(t, func(time.Time) string { return "" })
	x.run()
	a := grepAlerts(x.alerts(), "quota/max STALE")
	if len(a) != 1 || !strings.Contains(a[0], "max account max1: T3 sessions ran from Fri 10-16 14:59 with no seven-day rate_limit_event read") {
		t.Fatalf("want one STALE alert naming max1's T3 sessions with no event, got %q", x.alerts())
	}
	if rep := x.report(); rep.Status != "partial" || len(rep.Stale) != 1 {
		t.Errorf("status %s, Stale %q: want partial with max1 stale", rep.Status, rep.Stale)
	}
}

// A new thread with no event of its own yet is not a broken reader while another thread on its login had one read since
// it started (11-21 to 12-05: 11 of 326 T3 sessions had their first event over 45 min in).
func TestAT3SessionWithoutItsOwnEventIsCoveredByTheLoginsRead(t *testing.T) {
	x := t3Night(t, func(reset time.Time) string {
		return t3Event(qNow.Add(-30*time.Minute), "i-max1", sid(2), "e-1", 0.76, reset)
	})
	d1 := filepath.Join(x.root, "cfg-max1")
	x.hookRecord(sid(2), d1, "thread:fake-2")
	x.session("work", sid(2), "/work/axi", "", qNow.Add(-31*time.Minute), qNow.Add(-29*time.Minute))
	x.run()
	if a := grepAlerts(x.alerts(), "quota/max STALE"); len(a) != 0 {
		t.Errorf("want no STALE alert, got %q", a)
	}
}

// A store from before t3_read holds the T3 samples filed but no read rows: they count as read events (filed), else every
// open T3 thread would read "no rate_limit_event read" at install.
func TestT3SamplesFiledBeforeTheReadTableCountAsRead(t *testing.T) {
	x := t3Night(t, func(reset time.Time) string {
		return t3Event(qNow.Add(-61*time.Minute), "i-max1", sid(1), "e-1", 0.76, reset)
	})
	x.run()
	x.q("drop table t3_read")
	x.run()
	if a := grepAlerts(x.alerts(), "quota/max STALE"); len(a) != 0 {
		t.Errorf("want no STALE alert, got %q", a)
	}
	if n := x.one("select count(*) from t3_read where outcome = 'filed'"); n != "1" {
		t.Errorf("t3_read filed rows = %s, want 1 (the sample filed before)", n)
	}
}

// Review of bd19163: an event of another window (five-hour) read after the newest sample measures no weekly share, so it
// is no failure to file, and a bad event line is one; a skip from before the login's week is old news.
func TestT3EventsOfOtherWindowsAndOldSkipsAreNoAlertButABadLineIs(t *testing.T) {
	five := func(at time.Time) string {
		return `[` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `] NTIVE: {"providerSessionId":"provider-session:` +
			`provider-instance:i-max1:thread:x","event":{"payload":{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":` +
			`"five_hour","unifiedWindows":{"five_hour":{"utilization":0.5,"resetsAt":1}}},"uuid":"e-5","session_id":"` + sid(1) + `"}}}` + "\n"
	}
	for _, c := range []struct {
		name   string
		events func(reset time.Time) string
		alert  string // "" for none
	}{
		{"five-hour event", func(reset time.Time) string {
			return t3Event(qNow.Add(-61*time.Minute), "i-max1", sid(1), "e-1", 0.76, reset) + five(qNow.Add(-10*time.Minute))
		}, ""},
		{"skip of last week", func(reset time.Time) string {
			return t3Event(qNow.Add(-8*24*time.Hour), "i-gone", sid(1), "e-0", 0.2, reset.Add(-7*24*time.Hour))
		}, ""},
		{"five-hour events only", func(time.Time) string { return five(qNow.Add(-50 * time.Minute)) },
			"T3 sessions ran from Fri 10-16 14:59 with no seven-day rate_limit_event read"},
		{"bad line", func(reset time.Time) string {
			return t3Event(qNow.Add(-61*time.Minute), "i-max1", sid(1), "e-1", 0.76, reset) +
				strings.Replace(t3Event(qNow.Add(-10*time.Minute), "i-max1", sid(1), "e-2", 0.77, reset), `"seven_day":{`, `"seven_dax":{`, 1)
		}, "not filed (bad line: no seven_day utilization and resetsAt)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := t3Night(t, c.events)
			x.run()
			a := grepAlerts(x.alerts(), "quota/max STALE")
			switch {
			case c.alert == "" && len(a) != 0:
				t.Errorf("want no STALE alert, got %q", a)
			case c.alert != "" && (len(a) != 1 || !strings.Contains(a[0], c.alert)):
				t.Errorf("want one STALE alert with %q, got %q", c.alert, a)
			}
		})
	}
}

// A statusline session working unmeasured on the same login as a quiet T3 thread keeps the age rule.
func TestAStatuslineSessionNextToT3ThreadsKeepsTheAgeRule(t *testing.T) {
	x := t3Night(t, func(reset time.Time) string {
		return t3Event(qNow.Add(-61*time.Minute), "i-max1", sid(1), "e-1", 0.76, reset)
	})
	l1 := x.signIn(filepath.Join(x.root, "cfg-max1"), "u-fake-1") // the same login t3Night signed in
	x.session("personal", sid(2), "/work/demo", "", qNow.Add(-70*time.Minute), qNow.Add(-2*time.Minute))
	s := sampleAt(sid(2), qNow.Add(-70*time.Minute), 76, qNow.Add(3*24*time.Hour))
	s.Login = l1
	x.spool(s)
	x.run()
	a := grepAlerts(x.alerts(), "quota/max STALE")
	if len(a) != 1 || !strings.Contains(a[0], "max account max1: newest current-epoch sample") {
		t.Fatalf("want the age rule's STALE for max1, got %q", a)
	}
}
