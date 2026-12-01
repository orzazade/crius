package wakewatch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/testutil"
)

// What cmux 0.x prints when its app is not running (12-01 23:32, live).
const noSocket = "Error: No live cmux socket found. Tried:\n  /home/u/.local/state/cmux/cmux.sock\n  /tmp/cmux.sock"

// cmuxSweep runs one five-minute sweep at minute m: the clicks job (Clicks and Prompts on one tab read, as
// crius-wakewatch clicks does) and the five-minute Run, every cmux read giving read.
func cmuxSweep(t *testing.T, home string, f *fake, m int, read error) {
	t.Helper()
	at := t0.Add(time.Duration(m) * time.Minute)
	tabs := func() ([]Screen, error) { return nil, fmt.Errorf("cmux tree: exit status 1: %w", read) }
	if read == nil {
		tabs = func() ([]Screen, error) { return []Screen{}, nil }
	}
	cerr := Clicks(ClickDeps{Home: home, Now: at, Screens: tabs})
	perr := Prompts(PromptDeps{Home: home, Now: at, Screens: tabs,
		SendCrius: func(string) error { return nil }, SendTab: func(string, string) error { return nil },
		Live: func(string) error { return nil }, Push: func(string, string, string) error { return nil },
		CriusHeld: func() (time.Time, string, error) { return time.Time{}, "", nil }})
	_, _ = cerr, perr // a failed run says so on the bus (alertOnce); the lines are what count
	f.screens, f.scrErr, f.wsErr = nil, nil, nil
	f.tools = map[string]error{}
	if read != nil {
		f.scrErr = fmt.Errorf("cmux tree: exit status 1: %w", read)
		f.wsErr = fmt.Errorf("cmux tree: exit status 1: %w", read)
		f.tools["cmux"] = fmt.Errorf("exit status 1: %w (1-min load 2.1)", read)
	}
	if err := Run(f.deps(home, at)); err != nil {
		t.Fatal(m, err)
	}
}

// cmuxWakes gives every line that wakes Crius about cmux: the bus lines and the lines typed into Crius's tab.
func cmuxWakes(t *testing.T, home string, f *fake) []string {
	var out []string
	for _, l := range append(linesOf(t, home, "ALERT"), f.sent...) {
		if strings.Contains(strings.ToLower(l), "cmux") {
			out = append(out, l)
		}
	}
	return out
}

func cmuxRole(t *testing.T, home, project, role string, at time.Time) {
	testutil.Write(t, filepath.Join(home, "roles", project+"."+role+".json"), fmt.Sprintf(
		`{"session_id":"s-%s","state":"running","time":%q,"project":%q,"role":%q,"workspace":"workspace:2","surface":"surface:9"}`,
		role, at.Format(time.RFC3339), project, role))
}

// 12-01: no team ran in cmux, yet with the app closed every cmux watch said so: 7 lines on the bus and Crius woken 4
// times in 20 min. A closed cmux is a state: with no role living in it, every watch skips it quietly.
func TestCmuxClosedWithNoCmuxRoleWakesNobody(t *testing.T) {
	home := setup(t, nil)
	// a T3 role and a cmux role closed on purpose do not live in cmux
	testutil.Write(t, filepath.Join(home, "roles", "crius.lead.json"), `{"session_id":"crius-t3","time":"`+
		t0.Format(time.RFC3339)+`","project":"crius","role":"lead","t3_thread":"thread-1"}`)
	cmuxRole(t, home, "quotes", "old", t0)
	testutil.Write(t, filepath.Join(home, "roles", "quotes.old.closed"), "s-old\n")
	f := &fake{}
	for _, m := range []int{0, 5, 10} {
		cmuxSweep(t, home, f, m, errors.New(noSocket))
	}
	if got := cmuxWakes(t, home, f); len(got) != 0 {
		t.Fatalf("cmux closed with no cmux role: %d wake lines, want 0: %q", len(got), got)
	}
}

// A role that lives in cmux loses its tab when the app closes: one ALERT says so, once per close, and one INFO when
// cmux is back. The other cmux watches stay quiet meanwhile.
func TestCmuxClosedWithACmuxRoleAlertsOnceAndSaysWhenBack(t *testing.T) {
	home := setup(t, nil)
	cmuxRole(t, home, "quotes", "lead", t0.Add(-time.Hour))
	f := &fake{}
	for _, m := range []int{0, 5, 10} {
		cmuxSweep(t, home, f, m, errors.New(noSocket))
	}
	got := cmuxWakes(t, home, f)
	if len(got) != 1 || !strings.Contains(got[0], "cmux is closed") || !strings.Contains(got[0], "quotes:lead") {
		t.Fatalf("cmux closed with a cmux role: %d wake lines, want 1 that names quotes:lead: %q", len(got), got)
	}
	cmuxSweep(t, home, f, 15, nil)
	cmuxSweep(t, home, f, 20, nil)
	if back := linesOf(t, home, "INFO"); len(back) != 1 || !strings.Contains(back[0], "cmux is back") {
		t.Fatalf("cmux back: %q, want one INFO", back)
	}
	// the next close is said again
	cmuxSweep(t, home, f, 25, errors.New(noSocket))
	if got := cmuxWakes(t, home, f); len(got) != 2 {
		t.Fatalf("second close: %d wake lines, want 2: %q", len(got), got)
	}
}

// Positive control: cmux that answers with another error, or not at all, is a failed look and still wakes Crius.
func TestCmuxThatTimesOutStillAlerts(t *testing.T) {
	home := setup(t, nil)
	f := &fake{}
	for _, m := range []int{0, 5, 10} {
		cmuxSweep(t, home, f, m, errors.New("Error: Command timed out"))
	}
	got := cmuxWakes(t, home, f)
	var clicks, tabs, tool bool
	for _, l := range got {
		clicks = clicks || strings.Contains(l, "owner-click watch failed: ")
		tabs = tabs || strings.Contains(l, "the tab check failed to look")
		tool = tool || strings.Contains(l, "tool check: cmux does not answer")
	}
	if !clicks || !tabs || !tool {
		t.Fatalf("cmux timed out: clicks %v, tab check %v, tool check %v; want all three said: %q", clicks, tabs, tool, got)
	}
	if !CmuxClosed(errors.New("cmux tree: exit status 1: "+noSocket)) || CmuxClosed(errors.New("cmux tree: Command timed out")) || CmuxClosed(nil) {
		t.Fatal("CmuxClosed must key on cmux's own no-live-socket words only")
	}
}

// Review of 5f2527c, P1-2: the role file is written when a session takes the role, so a team that has run in cmux for
// two days still lives there when its session spoke a minute ago (its session file).
func TestALongRunningCmuxRoleStillLivesInCmux(t *testing.T) {
	home := setup(t, nil)
	cmuxRole(t, home, "axi", "leader", t0.Add(-48*time.Hour))
	testutil.Write(t, filepath.Join(home, "sessions", "s-leader.json"), `{"session_id":"s-leader","state":"idle","time":"`+
		t0.Add(-time.Minute).Format(time.RFC3339)+`","project":"axi","role":"leader","surface":"surface:9"}`)
	cmuxRole(t, home, "axi", "gone", t0.Add(-48*time.Hour)) // no session file: started and last seen two days ago
	roles, err := cmuxRoles(home, t0)
	if err != nil || len(roles) != 1 || roles[0] != "axi:leader" {
		t.Fatalf("cmux roles %q (%v), want [axi:leader]", roles, err)
	}
}

// Review of 5f2527c, P1-3: with cmux closed, Crius in a T3 thread whose messages are held is still pushed to the owner.
func TestCmuxClosedStillChecksCriusInAT3Thread(t *testing.T) {
	home := setup(t, nil)
	testutil.Write(t, CriusThreadFile(home), "thread-1\n")
	var pushed []string
	for _, m := range []int{0, 5, 11} {
		at := t0.Add(time.Duration(m) * time.Minute)
		err := Prompts(PromptDeps{Home: home, Now: at, Screens: func() ([]Screen, error) {
			return nil, fmt.Errorf("cmux tree: exit status 1: %s", noSocket)
		}, SendCrius: func(string) error { return nil }, SendTab: func(string, string) error { return nil },
			Live:      func(string) error { return nil },
			Push:      func(_, title, body string) error { pushed = append(pushed, title+": "+body); return nil },
			CriusHeld: func() (time.Time, string, error) { return t0.Add(-time.Minute), "thread busy", nil }})
		if err != nil {
			t.Fatal(m, err)
		}
	}
	if len(pushed) != 1 || !strings.Contains(pushed[0], "thread-1") {
		t.Fatalf("pushes %q, want one about thread-1", pushed)
	}
	if got := linesOf(t, home, "ALERT"); len(got) != 0 {
		t.Fatalf("cmux closed with no cmux role: ALERT lines %q", got)
	}
}

// Review of 5f2527c, P1-4: a closed cmux is no blind run. A role's death line that no longer holds is cleared, so its
// next death wakes Crius again.
func TestCmuxClosedIsNoBlindRun(t *testing.T) {
	home := setup(t, nil)
	testutil.Write(t, filepath.Join(home, "state", "wakewatch.json"), `{"Typed":{"dead:quotes.gone:s1":"`+
		t0.Add(-time.Hour).Format(time.RFC3339)+`"}}`)
	f := &fake{}
	cmuxSweep(t, home, f, 0, errors.New(noSocket))
	if st := testutil.Read(t, filepath.Join(home, "state", "wakewatch.json")); strings.Contains(st, "dead:quotes.gone:s1") {
		t.Fatalf("a dead line that no longer holds was kept while cmux is closed: %s", st)
	}
}

// Review of 5f2527c, P2-6: an INFO that is not posted keeps the mark, so the next run says cmux is back.
func TestCmuxBackThatCannotPostTriesAgain(t *testing.T) {
	home := setup(t, nil)
	testutil.Write(t, cmuxMark(home), "told\n")
	bus := filepath.Join(home, "bus")
	if err := os.Chmod(filepath.Join(bus, "crius.log"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := CmuxBack(home, t0); err == nil {
		t.Fatal("an INFO that was not posted gave no error")
	}
	os.Chmod(filepath.Join(bus, "crius.log"), 0o600)
	if err := CmuxBack(home, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if back := linesOf(t, home, "INFO"); len(back) != 1 {
		t.Fatalf("INFO lines %q, want 1 once the bus takes it", back)
	}
}

// Second review of the change, P2: a close takes every cmux role's Claude with it. The one ALERT names them; the
// dead-role check does not say each again while cmux stays closed.
func TestACmuxCloseIsOneWakeNotOnePerRole(t *testing.T) {
	home := setup(t, nil)
	cmuxRole(t, home, "quotes", "lead", t0)
	cmuxRole(t, home, "quotes", "qa", t0)
	f := &fake{ses: []Session{{Name: "quotes · lead", ID: "s-lead"}, {Name: "quotes · qa", ID: "s-qa"}}}
	cmuxSweep(t, home, f, 0, nil) // both live in cmux
	f.ses = nil
	for _, m := range []int{5, 10, 15, 20, 25, 30} {
		cmuxSweep(t, home, f, m, errors.New(noSocket))
	}
	var wakes []string
	for _, l := range append(linesOf(t, home, "ALERT"), f.sent...) {
		if strings.Contains(l, "cmux") || strings.Contains(l, "no live Claude") {
			wakes = append(wakes, l)
		}
	}
	if len(wakes) != 1 || !strings.Contains(wakes[0], "quotes:lead, quotes:qa") {
		t.Fatalf("a close with two cmux roles: %d wakes, want 1 naming both: %q", len(wakes), wakes)
	}
}

// Second review of the change, P2: a Claude still live in a cmux tab's surface while the app is closed has no restore
// record to read; that is the closed state, not an unreadable record.
func TestCmuxClosedIsNoUnreadRestoreRecord(t *testing.T) {
	home := setup(t, nil)
	role := hookState("s1", sessionstate.Idle, "quotes", "p3")
	dir := filepath.Join(t.TempDir(), ".claude-max")
	role.Config, role.Filed, role.Workspace = dir, dir, "W1"
	if err := sessionstate.WriteRole(filepath.Join(home, "roles"), role, true); err != nil {
		t.Fatal(err)
	}
	f := &fake{ses: []Session{{Name: "quotes · p3", ID: "s1"}}, states: []sessionstate.State{role}}
	for _, m := range []int{0, 5, 10} {
		cmuxSweep(t, home, f, m, errors.New(noSocket))
		f.rsErr = fmt.Errorf("cmux restore: %s", noSocket)
	}
	for _, l := range f.sent {
		if strings.Contains(l, "restore") {
			t.Fatalf("restore check while cmux is closed: %q", l)
		}
	}
	// positive control: the same record unreadable for another reason is still said
	for _, m := range []int{15, 20} {
		f.rsErr = errors.New("cmux restore: Command timed out")
		cmuxSweep(t, home, f, m, nil)
	}
	said := false
	for _, l := range f.sent {
		said = said || strings.Contains(l, "could not read a cmux tab's restore record")
	}
	if !said {
		t.Fatalf("an unreadable restore record was not said: %q", f.sent)
	}
}
