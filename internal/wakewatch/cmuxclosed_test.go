package wakewatch

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// What cmux 0.x prints when its app is not running (12-01 23:32, live).
const noSocket = "Error: No live cmux socket found. Tried: /home/u/.local/state/cmux/cmux.sock /tmp/cmux.sock"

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
