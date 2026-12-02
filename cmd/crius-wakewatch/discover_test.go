package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
	"github.com/orzazade/crius/internal/wakewatch"
)

// axiPrompt is the shape of AXI's screen on 12-02 (ThinkPad axi:lead), which sat on this ask for 9 h 20 min.
const axiPrompt = `● Deleting the old test app.

───────────────────────────────────────────────────────────────
 Bash command
   az group delete --name axi-test
   Delete the old test app

 Rule Bash(az * delete*) from user settings says to ask.
 Do you want to proceed?
 ❯ 1. Yes
   2. No
`

// fakeBox is a ThinkPad behind a fake ssh that runs the shell line here with a fake tmux in its PATH.
type fakeBox struct {
	t          *testing.T
	home, dir  string
	t0         time.Time
	crius      []string
	lastReport wakewatch.ProviderReport
}

func newFakeBox(t *testing.T) *fakeBox {
	t.Helper()
	b := &fakeBox{t: t, home: t.TempDir(), dir: t.TempDir(), t0: time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC)}
	t.Setenv("CRIUS_HOME", b.home)
	b.script("ssh", `for a; do line=$a; done
echo "$line" >>`+b.dir+`/ssh.log
if [ -e `+b.dir+`/down ]; then echo "ssh: connect to host 100.117.3.61 port 22: Operation timed out" >&2; exit 255; fi
PATH=`+b.dir+`/bin:/usr/bin:/bin exec /bin/sh -c "$line"
`)
	b.tmux(`case $1 in
list-panes) awk '{printf "%%%d /dev/pts/%d %s\n", NR, NR, $0}' ` + b.dir + `/panes ;;
capture-pane) for a; do target=$a; done; cat "` + b.dir + `/screen-$target" ;;
esac
`)
	b.script("ps", "cat "+b.dir+"/ps\n") // the Nth line of panes is on pts/N
	testutil.Write(t, filepath.Join(b.dir, "ps"), "?        systemd\npts/9    claude\n?        claude\n")
	testutil.Write(t, filepath.Join(b.home, "state", "playbook", "hosts.json"),
		`[{"name":"thinkpad","target":"u@h","ssh":["`+b.dir+`/bin/ssh"]}]`)
	b.screen("axi:lead", axiPrompt)
	return b
}

func (b *fakeBox) script(name, body string) {
	b.t.Helper()
	p := filepath.Join(b.dir, "bin", name)
	testutil.Write(b.t, p, "#!/bin/sh\n"+body)
	if err := os.Chmod(p, 0o700); err != nil {
		b.t.Fatal(err)
	}
}

func (b *fakeBox) tmux(body string)  { b.script("tmux", body) }
func (b *fakeBox) panes(text string) { testutil.Write(b.t, filepath.Join(b.dir, "panes"), text) }
func (b *fakeBox) screen(target, sc string) {
	testutil.Write(b.t, filepath.Join(b.dir, "screen-"+target), sc)
}
func (b *fakeBox) down()        { testutil.Write(b.t, filepath.Join(b.dir, "down"), "") }
func (b *fakeBox) up()          { os.Remove(filepath.Join(b.dir, "down")) }
func (b *fakeBox) said() string { return strings.Join(b.crius, "\n") }

func (b *fakeBox) sweep(min int) error {
	d := providerDeps(b.t0.Add(time.Duration(min) * time.Minute))
	d.Threads = func() ([]wakewatch.FailedThread, error) { return nil, nil }
	d.Post = func(string, string) error { return nil }
	d.SendCrius = func(s string) error { b.crius = append(b.crius, s); return nil }
	d.SendTab = func(wakewatch.RemoteTab, string) error { b.t.Error("typed into a tab"); return nil }
	var err error
	b.lastReport, err = wakewatch.ProviderErrors(d)
	return err
}

func (b *fakeBox) fine(min int) {
	b.t.Helper()
	if err := b.sweep(min); err != nil {
		b.t.Fatalf("sweep at +%d min: %v", min, err)
	}
}

// 12-01/02: AXI moved to the ThinkPad's axi:lead, nobody added it to provider-tabs.txt, and it sat on a permission prompt
// 23 h, then 9 h 20 min. A tab running claude is watched whether or not a file names it.
func TestUnlistedClaudeTabOnAPromptWakesCrius(t *testing.T) {
	b := newFakeBox(t)
	b.panes("1 claude axi:lead\n1 bash quotes:dev\n") // quotes:dev has no screen: a look at it would fail the sweep
	for _, min := range []int{0, 5, 10, 15} {
		b.fine(min)
	}
	if len(b.crius) != 1 || !strings.HasPrefix(b.crius[0], "permission prompt unanswered for 10 min in tab thinkpad axi:lead: first seen at 05:00,") {
		t.Fatalf("an unlisted claude tab sat on a prompt 15 min; Crius was told: %q", b.crius)
	}
	log, _ := os.ReadFile(filepath.Join(b.dir, "ssh.log"))
	if n := strings.Count(string(log), "list-panes"); n != 4 || strings.Contains(string(log), "quotes:dev") {
		t.Errorf("4 sweeps made %d list calls (one a box a sweep), or looked at a bash window:\n%s", n, log)
	}
}

// A listed tab still works, as an extra the box's list would not give; one that is both wakes Crius once.
func TestListedTabIsAnExtra(t *testing.T) {
	b := newFakeBox(t)
	b.panes("1 claude axi:lead\n1 node staffy:builder\n")
	b.screen("staffy:builder", axiPrompt)
	testutil.Write(t, wakewatch.ProviderTabsFile(b.home), "thinkpad staffy:builder\nthinkpad axi:lead\n")
	b.fine(0)
	b.fine(10)
	if len(b.crius) != 2 || b.lastReport.Tabs != 2 || !strings.Contains(b.said(), "tab thinkpad axi:lead") || !strings.Contains(b.said(), "tab thinkpad staffy:builder") {
		t.Fatalf("crius %q report %+v", b.crius, b.lastReport)
	}
}

// No tmux server, no tmux: no tabs there, and an earlier timer of a tab there is dropped.
func TestNoTmuxServerIsNoTabs(t *testing.T) {
	for name, tmux := range map[string]string{
		"no server": `echo "no server running on /tmp/tmux-1000/default" >&2; exit 1`,
		"no socket": `echo "error connecting to /tmp/tmux-1000/default (No such file or directory)" >&2; exit 1`,
		"no tmux":   `echo "sh: 1: tmux: not found" >&2; exit 127`,
	} {
		t.Run(name, func(t *testing.T) {
			b := newFakeBox(t)
			b.panes("1 claude axi:lead\n")
			b.fine(0)
			was, err := os.ReadFile(filepath.Join(b.dir, "bin", "tmux"))
			if err != nil {
				t.Fatal(err)
			}
			b.tmux(tmux + "\n")
			b.fine(5)
			b.fine(6)
			b.script("tmux", strings.TrimPrefix(string(was), "#!/bin/sh\n"))
			b.fine(11) // the tab is back: timed afresh
			if len(b.crius) != 0 || b.lastReport.Prompts != 1 {
				t.Fatalf("crius %q report %+v", b.crius, b.lastReport)
			}
		})
	}
}

// Any other failure is a failed look: said on the second in a row, and the last known tab keeps its timer.
func TestUnlistableBoxIsAFailedLook(t *testing.T) {
	for name, fail := range map[string]struct {
		do   func(b *fakeBox)
		want string
	}{
		"ssh":         {func(b *fakeBox) { b.down() }, "Operation timed out"},
		"tmux":        {func(b *fakeBox) { b.tmux("echo 'server exited unexpectedly' >&2; exit 1\n") }, "server exited unexpectedly"},
		"permission":  {func(b *fakeBox) { b.tmux("echo 'error connecting to /tmp/x (Permission denied)' >&2; exit 1\n") }, "Permission denied"},
		"broken tmux": {func(b *fakeBox) { b.tmux("echo 'error while loading shared libraries: x' >&2; exit 127\n") }, "shared libraries"},
		"cut short":   {func(b *fakeBox) { b.script("ssh", "echo '%1 /dev/pts/1 1 claude axi:lead'; echo 'rc 0'\n") }, "cut short"},
		"ps":          {func(b *fakeBox) { b.script("ps", "exit 1\n") }, "cut short or failed"},
		"no hosts":    {func(b *fakeBox) { os.Remove(hostsFile()) }, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newFakeBox(t)
			b.panes("1 claude axi:lead\n")
			b.fine(0)
			saved := map[string][]byte{}
			for _, p := range []string{filepath.Join(b.dir, "bin", "ssh"), filepath.Join(b.dir, "bin", "tmux"), filepath.Join(b.dir, "bin", "ps"), hostsFile()} {
				saved[p], _ = os.ReadFile(p)
			}
			fail.do(b)
			for i, at := range []int{5, 10, 15} {
				err := b.sweep(at)
				if err == nil || !strings.Contains(err.Error(), fail.want) {
					t.Fatalf("+%d min: err %v, want %q", at, err, fail.want)
				}
				if want := min(i, 1); len(b.crius) != want {
					t.Fatalf("+%d min: crius %q, want %d line(s)", at, b.crius, want)
				}
			}
			if !strings.Contains(b.crius[0], "could not look at the ") || !strings.Contains(b.crius[0], fail.want) {
				t.Fatalf("crius %q", b.crius)
			}
			for p, text := range saved {
				testutil.Write(t, p, string(text))
			}
			b.up()
			b.fine(20)
			if len(b.crius) != 2 || !strings.HasPrefix(b.crius[1], "permission prompt unanswered for 20 min in tab thinkpad axi:lead: first seen at 05:00,") {
				t.Fatalf("the failed looks reset the tab's timer: %q", b.crius)
			}
		})
	}
}

// A claude window the sweep cannot read by name is a failed look, not skipped; the other tabs are still watched, and no
// part of the name reaches a shell.
func TestOddClaudeWindowIsLoud(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"1 claude axi:my lead; touch PWNED", `"axi:my lead; touch PWNED" is not a tmux session:window`},
		{"1 claude axi:2", `"axi:2" is not a tmux session:window`},
		{"1 claude axi:$(id)", `"axi:$(id)" is not a tmux session:window`},
		{"0 claude axi:side", "not the window's active one"},
		{"garbage", `line "%2 /dev/pts/2 garbage"`},
	} {
		t.Run("window", func(t *testing.T) {
			b := newFakeBox(t)
			b.panes("1 claude axi:lead\n" + c.line + "\n")
			for _, min := range []int{0, 5} {
				if err := b.sweep(min); err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("+%d min: err %v, want %q", min, err, c.want)
				}
			}
			if len(b.crius) != 1 || !strings.Contains(b.crius[0], c.want) {
				t.Fatalf("crius %q", b.crius)
			}
			b.sweep(10)
			if len(b.crius) != 2 || !strings.Contains(b.crius[1], "in tab thinkpad axi:lead: first seen at 05:00") {
				t.Fatalf("the other tab: crius %q", b.crius)
			}
			log, _ := os.ReadFile(filepath.Join(b.dir, "ssh.log"))
			if strings.Contains(string(log), "PWNED") || strings.Contains(string(log), "$(id)") {
				t.Fatalf("the name reached a shell:\n%s", log)
			}
		})
	}
}

// A window not running claude is not looked at, whatever its name; nor is it once claude has left it.
func TestOtherWindowsAreNotLookedAt(t *testing.T) {
	b := newFakeBox(t)
	b.panes("1 bash axi:lead\n1 tmux: server odd name:x y\n0 vim axi:claude \n")
	for _, min := range []int{0, 5, 10, 15} {
		b.fine(min)
	}
	if len(b.crius) != 0 || b.lastReport.Tabs != 0 {
		t.Fatalf("crius %q report %+v", b.crius, b.lastReport)
	}
}

// Review P1: tmux names the shell of a pane whose shell started claude and stayed; claude on its terminal is watched.
func TestClaudeUnderAShellIsWatched(t *testing.T) {
	b := newFakeBox(t)
	b.panes("1 bash axi:lead\n1 bash axi:shell\n")
	testutil.Write(t, filepath.Join(b.dir, "ps"), "pts/1    bash\npts/1    claude\npts/2    bash\n")
	b.fine(0)
	b.fine(10)
	if len(b.crius) != 1 || !strings.Contains(b.crius[0], "in tab thinkpad axi:lead") || b.lastReport.Tabs != 1 {
		t.Fatalf("crius %q report %+v", b.crius, b.lastReport)
	}
}

// Review P2: a tab that turns odd for a sweep keeps its timer, so its prompt is said once.
func TestATabTurnedOddKeepsItsTimer(t *testing.T) {
	b := newFakeBox(t)
	b.panes("1 claude axi:lead\n")
	b.fine(0)
	b.panes("0 claude axi:lead\n")
	if err := b.sweep(5); err == nil {
		t.Fatal("claude in an inactive pane: no failed look")
	}
	b.panes("1 claude axi:lead\n")
	b.fine(10)
	b.fine(15)
	if len(b.crius) != 1 || !strings.Contains(b.crius[0], "first seen at 05:00") {
		t.Fatalf("crius %q", b.crius)
	}
}

// Review P2: one window under two grouped sessions is one tab.
func TestGroupedSessionsAreOneTab(t *testing.T) {
	tabs, odd, err := parsePanes("thinkpad", "%1 /dev/pts/1 1 claude a:w\n%1 /dev/pts/1 1 claude a2:w\nrc 0\npts/1 claude\nps 0\n")
	if len(tabs) != 1 || tabs[0].Target != "a:w" || len(odd) != 0 || err != nil {
		t.Fatalf("%v %v %v", tabs, odd, err)
	}
}

// An unlistable box keeps the ask and frozen timers too.
func TestUnlistableBoxKeepsAskAndFrozenTimers(t *testing.T) {
	b := newFakeBox(t)
	testutil.Write(t, wakewatch.ProviderStateFile(b.home), `{"Asks":{"thinkpad axi:lead":{"Hash":"askhash"}},"Frozen":{"thinkpad axi:lead":{"Key":"frozenkey"}}}`)
	b.down()
	if b.sweep(0) == nil {
		t.Fatal("ssh down: no failed look")
	}
	st, err := os.ReadFile(wakewatch.ProviderStateFile(b.home))
	if err != nil || !strings.Contains(string(st), "askhash") || !strings.Contains(string(st), "frozenkey") {
		t.Fatalf("err %v state %s", err, st)
	}
}
