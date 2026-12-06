package ingest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// B7 small fresh sessions: a lead or builder whose context passes 120K is told once, on its own bus, to write its
// handoff and ask Crius to restart it; the line names whether its status file has a handoff.

var ctxNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func ctxCase(t *testing.T) (*ic, string) {
	clock = func() time.Time { return ctxNow }
	t.Cleanup(func() { clock = time.Now })
	root, _ := testutil.Temp(t)
	status := filepath.Join(root, "STATUS.md")
	testutil.Write(t, status, "## GOAL (2026-12-07 09:00)\nGoal: g\n- [ ] m\nDone: 0% (milestones)\nNext: m\nNeeds owner: nothing\n")
	x := newIC(t, cfg{extra: `
[projects.shop]
persona = "work"
accounts = ["max"]
cwd = ["/work/shop"]
repos = []
team_logs = []
artifact_dirs = []
[projects.shop.leads]
lead = "` + status + `"
`})
	return x, status
}

// ctxTurn appends one main request of ctx prompt tokens (fresh input + cache read + cache write) at at.
func (x *ic) ctxTurn(sid, req string, at time.Time, ctx int) {
	x.t.Helper()
	appendFile(x.t, filepath.Join(x.work, "-p", sid+".jsonl"),
		lines(assistant(A{Req: req, TS: iso(at), In: 1000, CR: ctx - 1000 - 500, CW: 500, Out: 200})))
}

func (x *ic) ctxStart(sid, role string, at time.Time) {
	x.t.Helper()
	os.MkdirAll(filepath.Join(x.work, "-p"), 0o755)
	appendFile(x.t, filepath.Join(x.work, "-p", sid+".jsonl"),
		lines(prompt("p-"+sid, iso(at), "[crius account=max project=shop role="+role+"]\n", "", "/work/shop")))
}

func (x *ic) shopBus() []string {
	x.t.Helper()
	b, err := os.ReadFile(filepath.Join(x.home, "bus", "shop.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		x.t.Fatal(err)
	}
	return grepAlerts(strings.Split(strings.TrimSpace(string(b)), "\n"), " ALERT crius:ingest -> ")
}

func TestContextAlertOnceAtTheCrossing(t *testing.T) {
	x, status := ctxCase(t)
	lead := "aaaaaaaa-0000-0000-0000-00000000000a"
	x.ctxStart(lead, "lead", ctxNow.Add(-20*time.Minute))
	x.ctxTurn(lead, "r1", ctxNow.Add(-10*time.Minute), 90000)
	x.ctxTurn(lead, "r2", ctxNow.Add(-5*time.Minute), 119000)
	x.run()
	if a := x.shopBus(); len(a) != 0 {
		t.Fatalf("context 119K is under the 120K line: want no ALERT, got %q", a)
	}
	x.ctxTurn(lead, "r3", ctxNow.Add(-4*time.Minute), 131000)
	x.run()
	a := x.shopBus()
	if len(a) != 1 {
		t.Fatalf("context 131K: want one ALERT, got %q", a)
	}
	// the instruction comes first: fit cuts a long line at its end, so a long status note must not cut it off
	for _, w := range []string{"-> shop:lead — context 131K: write your 1-page handoff (" + status +
		") and ask Crius to restart you (session aaaaaaaa; no ## Handoff section)"} {
		if !strings.Contains(a[0], w) {
			t.Errorf("ALERT %q lacks %q", a[0], w)
		}
	}
	x.ctxTurn(lead, "r4", ctxNow.Add(-3*time.Minute), 150000)
	x.run()
	x.run()
	if a := x.shopBus(); len(a) != 1 {
		t.Fatalf("still above 120K with no compaction: want the one ALERT, not a repeat, got %q", a)
	}
	// A compaction drops the context; passing 120K again is a new crossing, told once more, now with the handoff.
	appendFile(t, status, "\n## Handoff\nwhere things are\nopen items\n")
	appendFile(t, filepath.Join(x.work, "-p", lead+".jsonl"), lines(compaction("c1", iso(ctxNow.Add(-2*time.Minute)))))
	x.ctxTurn(lead, "r5", ctxNow.Add(-2*time.Minute+time.Second), 30000)
	x.run()
	if a := x.shopBus(); len(a) != 1 {
		t.Fatalf("after the compaction at 30K: want no new ALERT, got %q", a)
	}
	x.ctxTurn(lead, "r6", ctxNow.Add(-time.Minute), 125000)
	x.run()
	x.run()
	a = x.shopBus()
	if len(a) != 2 || !strings.Contains(a[1], "context 125K") || !strings.Contains(a[1], "handoff ok (2 lines))") {
		t.Fatalf("second crossing: want one more ALERT naming 125K and the handoff, got %q", a)
	}
}

func TestContextAlertForABuilderAndNotForOldOrUnfiledSessions(t *testing.T) {
	x, _ := ctxCase(t)
	b := "bbbbbbbb-0000-0000-0000-00000000000b"
	x.ctxStart(b, "build", ctxNow.Add(-20*time.Minute))
	x.ctxTurn(b, "b1", ctxNow.Add(-5*time.Minute), 140000)
	// A lead whose last turn was 3 hours ago is not live: no alert on the first run after this check ships.
	old := "cccccccc-0000-0000-0000-00000000000c"
	x.ctxStart(old, "lead", ctxNow.Add(-4*time.Hour))
	x.ctxTurn(old, "o1", ctxNow.Add(-3*time.Hour), 300000)
	// A session with no role (a helper started by a program) is no lead or builder.
	u := "dddddddd-0000-0000-0000-00000000000d"
	appendFile(t, filepath.Join(x.work, "-p", u+".jsonl"), lines(prompt("p-"+u, iso(ctxNow.Add(-9*time.Minute)), "hi", "", "/work/shop")))
	x.ctxTurn(u, "u1", ctxNow.Add(-5*time.Minute), 200000)
	x.run()
	a := x.shopBus()
	if len(a) != 1 {
		t.Fatalf("want one ALERT, for the builder only, got %q", a)
	}
	for _, w := range []string{"-> shop:build — ", "context 140K", "no status file for shop:build in projects.toml"} {
		if !strings.Contains(a[0], w) {
			t.Errorf("ALERT %q lacks %q", a[0], w)
		}
	}
}

// Review P2: the line goes to the role, so a lead restarted before the next ingest run must not get its old session's
// "restart you".
func TestContextAlertSkipsASessionItsRoleHasMovedOnFrom(t *testing.T) {
	x, _ := ctxCase(t)
	old, fresh := "eeeeeeee-0000-0000-0000-00000000000e", "ffffffff-0000-0000-0000-00000000000f"
	x.ctxStart(old, "lead", ctxNow.Add(-20*time.Minute))
	x.ctxTurn(old, "e1", ctxNow.Add(-6*time.Minute), 150000)
	x.ctxStart(fresh, "lead", ctxNow.Add(-4*time.Minute))
	x.ctxTurn(fresh, "f1", ctxNow.Add(-3*time.Minute), 20000)
	x.run()
	if a := x.shopBus(); len(a) != 0 {
		t.Fatalf("shop:lead runs in a fresh session at 20K: want no ALERT, got %q", a)
	}
}

// Review P3: a status file that cannot be read is named as such.
func TestContextAlertNamesAnUnreadableStatusFile(t *testing.T) {
	x, status := ctxCase(t)
	if err := os.Remove(status); err != nil {
		t.Fatal(err)
	}
	s := "abababab-0000-0000-0000-0000000000ab"
	x.ctxStart(s, "lead", ctxNow.Add(-20*time.Minute))
	x.ctxTurn(s, "s1", ctxNow.Add(-time.Minute), 200000)
	x.run()
	if a := x.shopBus(); len(a) != 1 || !strings.Contains(a[0], "and ask Crius to restart you (session abababab; status file unreadable: ") {
		t.Fatalf("want one ALERT naming the unreadable status file, got %q", a)
	}
}
