package main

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

// t3MoveRig is role team:dev, running as T3 thread mcp:th-1 on provider instance claude-m3 (account max3, folder m3),
// with max1 (folder m1, instance claude-m1) picked. A fake t3 answers each `thread show` from busy (one per read, the
// last repeats) and the thread's current instance; the switch, the bus line and every t3 call are recorded.
type t3MoveRig struct {
	home, m1, m3 string
	inst         string // the thread's provider instance now
	busy         []bool // one per read of the thread; the last repeats
	calls        []string
	sent         []string // stdin of each t3 thread send
	posts        []string
	switches     []string // thread instance model of each switch
	clock        time.Time
	said         strings.Builder
	mv           mover
}

func newT3MoveRig(t *testing.T) *t3MoveRig {
	t.Helper()
	x := &t3MoveRig{home: t.TempDir(), inst: "claude-m3", busy: []bool{false}, clock: time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)}
	d := t.TempDir()
	x.m1, x.m3 = filepath.Join(d, ".claude-m1"), filepath.Join(d, ".claude-m3")
	for _, dir := range []string{x.m1, x.m3} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Write(t, filepath.Join(x.home, "accounts.toml"), "[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+x.m1+
		"\"]\n[[account]]\nname = \"max3\"\nplan = \"max\"\ndirs = [\""+x.m3+"\"]\n")
	s := sessionstate.State{SessionID: "6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b", Cwd: "/w/team", Project: "team", Role: "dev",
		Config: x.m3, Filed: x.m3, Thread: "mcp:th-1"}
	if err := sessionstate.WriteRole(filepath.Join(x.home, "roles"), s, true); err != nil {
		t.Fatal(err)
	}
	x.mv = mover{home: x.home, want: "max1",
		pick: func(project, want, config string) (string, string, error) {
			if want != "max1" {
				return "", "", fmt.Errorf("no Max row named %q in accounts.toml", want)
			}
			return "max1", x.m1, nil
		},
		t3: t3Mover{home: x.home, wait: time.Second, limit: 4 * time.Second, log: &x.said,
			now:   func() time.Time { return x.clock },
			sleep: func(d time.Duration) { x.clock = x.clock.Add(d) },
			instances: func() (map[string]string, error) {
				return map[string]string{"claude-m1": x.m1, "claude-m3": x.m3}, nil
			},
			cli: func(stdin string, args ...string) (string, error) {
				x.calls = append(x.calls, strings.Join(args, " "))
				switch args[1] {
				case "send":
					x.sent = append(x.sent, stdin)
					return `{"threadId":"mcp:th-1","status":"queued"}`, nil
				case "show":
					b := x.busy[0]
					if len(x.busy) > 1 {
						x.busy = x.busy[1:]
					}
					status, active := "completed", "null"
					if b {
						status, active = "running", `"run:7"`
					}
					return fmt.Sprintf(`{"thread":{"threadId":"mcp:th-1","status":%q,"activeRunId":%s,"providerInstanceId":%q,`+
						`"model":"claude-opus-5-5","runCount":7,"pendingRequestCount":0,"pendingBackgroundTasks":[]},`+
						`"messages":[{"role":"assistant","text":"row done ✅"}]}`, status, active, x.inst), nil
				}
				return "", fmt.Errorf("unexpected t3 %q", args)
			},
			post: func(project, role, text string) error {
				x.posts = append(x.posts, project+" "+role+" "+text)
				return nil
			},
			switchTo: func(thread, instance, model string) error {
				x.switches = append(x.switches, thread+" "+instance+" "+model)
				x.inst = instance
				return nil
			},
		}}
	return x
}

// filed is the folder the role's file names now.
func (x *t3MoveRig) filed(t *testing.T) string {
	t.Helper()
	r, err := sessionstate.ReadRole(filepath.Join(x.home, "roles"), "team", "dev")
	if err != nil {
		t.Fatal(err)
	}
	return r.Filed
}

// neverFresh fails the test when the move started a thread or asked for a fresh context: a move keeps the same thread
// (owner 10-30: never a fresh session).
func (x *t3MoveRig) neverFresh(t *testing.T) {
	t.Helper()
	for _, c := range x.calls {
		if strings.HasPrefix(c, "thread start") || strings.Contains(c, "fresh") {
			t.Errorf("t3 %q: a move never starts a thread or a fresh context", c)
		}
	}
	for _, s := range x.switches {
		if !strings.HasPrefix(s, "mcp:th-1 ") {
			t.Errorf("switched %q, want the role's own thread mcp:th-1", s)
		}
	}
}

// An idle thread is switched at once to the instance of the picked account's folder, with its model kept, read back
// on that instance, filed on that folder, and told once to continue. No bus line: nothing had to end.
func TestAnIdleT3ThreadIsSwitchedReadBackAndToldToContinue(t *testing.T) {
	x := newT3MoveRig(t)
	out, err := x.mv.move("team", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if want := "OK team dev T3 thread mcp:th-1 moved max3 -> max1: provider instance claude-m3 -> claude-m1"; !strings.HasPrefix(out, want) {
		t.Errorf("out %q, want it to open with %q", out, want)
	}
	if len(x.switches) != 1 || x.switches[0] != "mcp:th-1 claude-m1 claude-opus-5-5" {
		t.Errorf("switches %q", x.switches)
	}
	if len(x.sent) != 1 || x.sent[0] != "moved to max1, same thread; continue" {
		t.Errorf("sent %q", x.sent)
	}
	if len(x.posts) != 0 {
		t.Errorf("bus lines %q for an idle thread", x.posts)
	}
	if got := x.filed(t); got != x.m1 {
		t.Errorf("filed on %s, want %s", got, x.m1)
	}
	last := x.calls[len(x.calls)-1]
	if last != "thread send --json mcp:th-1 -" {
		t.Errorf("last t3 call %q, want the send after the read-back", last)
	}
	x.neverFresh(t)
}

// A busy thread gets one bus line asking the role to end its turn with nothing running, however many reads it stays
// busy, and is switched only once a read finds it idle.
func TestABusyT3ThreadGetsOneBusLineAndIsSwitchedOnceIdle(t *testing.T) {
	x := newT3MoveRig(t)
	x.busy = []bool{true, true, true, false}
	if _, err := x.mv.move("team", "dev"); err != nil {
		t.Fatal(err)
	}
	if len(x.posts) != 1 || !strings.HasPrefix(x.posts[0], "team dev ") || !strings.Contains(x.posts[0], "end your turn with nothing running") {
		t.Errorf("bus lines %q, want one to team dev", x.posts)
	}
	if len(x.switches) != 1 {
		t.Fatalf("switches %q", x.switches)
	}
	shows := 0
	for _, c := range x.calls {
		if strings.HasPrefix(c, "thread show") {
			shows++
		}
	}
	if shows != 5 { // the first look (busy), 2 busy reads and the idle one of the wait, the read-back
		t.Errorf("%d reads of the thread, want 5: %q", shows, x.calls)
	}
	if !strings.Contains(x.said.String(), "a run is open") {
		t.Errorf("the wait said %q, want what it waits on", x.said.String())
	}
	x.neverFresh(t)
}

// A thread still busy at the time limit fails loudly: the error names the thread, how long it waited, what held it and
// that nothing moved. Nothing is switched, filed or sent.
func TestAT3MoveThatOutwaitsItsLimitFailsLoudlyNamingTheState(t *testing.T) {
	x := newT3MoveRig(t)
	x.busy = []bool{true}
	_, err := x.mv.move("team", "dev")
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"T3 thread mcp:th-1 is still busy after 4s (limit 4s)", "a run is open", "nothing moved", "still on max3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q, want %q in it", err, want)
		}
	}
	if len(x.switches) != 0 || len(x.sent) != 0 || len(x.posts) != 1 {
		t.Errorf("switches %q, sent %q, bus lines %q", x.switches, x.sent, x.posts)
	}
	if got := x.filed(t); got != x.m3 {
		t.Errorf("filed on %s", got)
	}
}

// An account no row names fails before anything is read or switched: no guess.
func TestAT3MoveToAnUnknownAccountFailsWithoutAGuess(t *testing.T) {
	x := newT3MoveRig(t)
	x.mv.want = "max9"
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), `no Max row named "max9"`) {
		t.Errorf("err %v", err)
	}
	if len(x.switches) != 0 || len(x.sent) != 0 || len(x.posts) != 0 {
		t.Errorf("switches %q, sent %q, bus lines %q", x.switches, x.sent, x.posts)
	}
}

// The account's folder must be the home of exactly one enabled T3 Claude instance: none, or two, fails and names them.
func TestAT3MoveNeedsExactlyOneInstanceInTheAccountsFolder(t *testing.T) {
	for name, tc := range map[string]struct {
		instances map[string]string
		want      string
	}{
		"none": {map[string]string{"claude-m3": "M3"}, "no enabled T3 Claude provider instance runs in M1 (account max1)"},
		"two":  {map[string]string{"claude-m3": "M3", "claude-a": "M1", "claude-b": "M1"}, "T3 provider instances claude-a, claude-b all run in M1 (account max1)"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newT3MoveRig(t)
			all := map[string]string{}
			for id, dir := range tc.instances {
				all[id] = map[string]string{"M1": x.m1, "M3": x.m3}[dir]
			}
			x.mv.t3.instances = func() (map[string]string, error) { return all, nil }
			_, err := x.mv.move("team", "dev")
			want := strings.ReplaceAll(tc.want, "M1", x.m1)
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "nothing moved") {
				t.Errorf("err %v, want %q", err, want)
			}
			if len(x.switches) != 0 || len(x.sent) != 0 {
				t.Errorf("switches %q, sent %q", x.switches, x.sent)
			}
		})
	}
}

// A thread on an instance T3's settings do not list as an enabled Claude instance has no known account to move from.
func TestAT3ThreadOnAnUnknownInstanceIsNotMoved(t *testing.T) {
	x := newT3MoveRig(t)
	x.inst = "claude-gone"
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), `runs on provider instance "claude-gone", which T3's settings list as no enabled Claude instance`) {
		t.Errorf("err %v", err)
	}
	if len(x.switches) != 0 {
		t.Errorf("switches %q", x.switches)
	}
}

// The t3 CLI has no command that changes a thread's provider instance (t3 v0.1.11: thread list, start, send, show).
// Without a switch, -move waits for idle, then stops loudly with the one T3 call to make and the command that finishes
// the move; nothing is filed or sent. Run again once the thread is on the new instance, it reads that back, files the
// role on the new folder and tells it to continue, once: a third run finds nothing to move.
func TestWithoutASwitchTheMoveNamesTheCallAndASecondRunFinishesIt(t *testing.T) {
	x := newT3MoveRig(t)
	x.mv.t3.switchTo = noSwitch
	_, err := x.mv.move("team", "dev")
	if err == nil || !errors.Is(err, errNoSwitch) {
		t.Fatalf("err %v, want errNoSwitch", err)
	}
	for _, want := range []string{"thread mcp:th-1 is idle", `t3_thread_configure threadId=mcp:th-1 modelSelection={"instanceId":"claude-m1","model":"claude-opus-5-5"}`,
		"crius-spawn -move -account max1 team dev"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err %q, want %q in it", err, want)
		}
	}
	if len(x.sent) != 0 || x.filed(t) != x.m3 {
		t.Errorf("sent %q, filed %s", x.sent, x.filed(t))
	}
	x.inst = "claude-m1" // switched in T3 by the MCP tool
	out, err := x.mv.move("team", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "OK team dev T3 thread mcp:th-1 moved max3 -> max1") {
		t.Errorf("out %q", out)
	}
	if len(x.sent) != 1 || x.filed(t) != x.m1 {
		t.Errorf("sent %q, filed %s", x.sent, x.filed(t))
	}
	_, err = x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "already on max1") || len(x.sent) != 1 {
		t.Errorf("third run: err %v, sent %q", err, x.sent)
	}
	x.neverFresh(t)
}

// A switch that does not read back on the new instance fails loudly; the role is neither filed there nor told.
func TestAT3SwitchThatDoesNotReadBackFailsLoudly(t *testing.T) {
	x := newT3MoveRig(t)
	x.mv.t3.switchTo = func(thread, instance, model string) error { x.switches = append(x.switches, thread); return nil }
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), `T3 thread mcp:th-1 runs on provider instance "claude-m3" after the switch, not "claude-m1"`) {
		t.Errorf("err %v", err)
	}
	if len(x.sent) != 0 || x.filed(t) != x.m3 {
		t.Errorf("sent %q, filed %s", x.sent, x.filed(t))
	}
}

// A role whose thread runs on another machine (t3-remote-threads) is refused by name: this Mac's T3 settings do not
// say which instance there runs which account.
func TestAT3RoleOnAnotherMachineIsRefusedByName(t *testing.T) {
	x := newT3MoveRig(t)
	testutil.Write(t, filepath.Join(x.home, "state", "t3-remote-threads"), "team:dev legion mcp:th-9\n")
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "team dev runs as T3 thread mcp:th-9 on legion") {
		t.Errorf("err %v", err)
	}
	if len(x.calls) != 0 || len(x.switches) != 0 {
		t.Errorf("t3 %q, switches %q", x.calls, x.switches)
	}
	// a line that names the role but cannot be used (a machine the watch does not reach) is failed to look, not "local"
	testutil.Write(t, filepath.Join(x.home, "state", "t3-remote-threads"), "team:dev mars mcp:th-9\n")
	_, err = x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "names team:dev on a line it cannot use") || len(x.calls) != 0 {
		t.Errorf("bad line: err %v, t3 %q", err, x.calls)
	}
}

// postAsk runs <home>/bin/bus-post on the project's bus log, <home>/bus/<project>.log, as crius:lead to project:role,
// with the hex words of the text marked as no commit (SAY_NOT_SHA). Its exit 5 is posted; 8 is posted but not handed to
// the role's thread, which is said; any other failure names what bus-post said.
func TestPostAskRunsBusPostOnTheProjectsLog(t *testing.T) {
	home := t.TempDir()
	args := filepath.Join(home, "args")
	testutil.Write(t, filepath.Join(home, "bin", "bus-post"), "#!/bin/sh\nprintf '%s|' \"$@\" > "+args+"\necho \"$SAY_NOT_SHA\" >> "+args+
		"\necho 'bus-post: said this' >&2\nexit $(cat "+filepath.Join(home, "rc")+" 2>/dev/null || echo 0)\n")
	if err := os.Chmod(filepath.Join(home, "bin", "bus-post"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ rc, want string }{{"0", ""}, {"5", ""}, {"8", "posted, but not handed to its T3 thread"}, {"2", "bus-post: said this"}} {
		testutil.Write(t, filepath.Join(home, "rc"), tc.rc)
		err := postAsk(home, "team", "dev", "busy: job 5f3a9c1e runs")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("exit %s: err %v, want %q", tc.rc, err, tc.want)
		}
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "bus", "team.log") + "|ASK|crius:lead|team:dev|busy: job 5f3a9c1e runs|5f3a9c1e\n"
	if string(b) != want {
		t.Errorf("bus-post got %q, want %q", b, want)
	}
}
