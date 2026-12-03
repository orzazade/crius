package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/launch"
	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/t3cli"
	"github.com/orzazade/crius/internal/testutil"
)

// t3MoveRig is role team:dev, its Claude session sid running as T3 thread mcp:th-1 on provider instance claude-m3
// (account max3, folder m3), with max1 (folder m1, instance claude-m1) picked. A fake t3 answers each `thread show`
// from reads (one per read, the last repeats) and the thread's current instance and model; the switch, the bus line,
// the message that tells the role, and every t3 call are recorded. Once told, the thread's next turn files session
// after (sid unless a test changes it) for the thread in crius-hook's session records.
type t3MoveRig struct {
	home, m1, m3 string
	inst, model  string   // the thread's provider instance and model now
	reads        []string // the thread's state per read, the last repeats: idle, busy, job, hourglass, failed
	calls        []string // t3 calls, and "tell" when the role is told
	sent         []string // what the role was told
	tellErr      error
	posts        []string
	switches     []string // thread instance model of each switch
	sid, after   string   // the role's session, and the one the thread runs once told ("" files none)
	afterIn      string   // the folder the told turn runs in (default m1)
	lateEnd      bool     // the old session logs an event after the told moment (its SessionEnd)
	child        bool     // the told turn runs a `claude -p`, filed under the thread
	staleReads   int      // reads of the session records on which the told turn's record still shows the old folder
	sessionReads int
	toldAt       time.Time
	clock        time.Time
	said         strings.Builder
	mv           mover
}

func newT3MoveRig(t *testing.T) *t3MoveRig {
	t.Helper()
	x := &t3MoveRig{home: t.TempDir(), inst: "claude-m3", model: "claude-opus-5-5", reads: []string{"idle"},
		sid: "6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b", clock: time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)}
	x.after = x.sid
	d := t.TempDir()
	x.m1, x.m3 = filepath.Join(d, ".claude-m1"), filepath.Join(d, ".claude-m3")
	for _, dir := range []string{x.m1, x.m3} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Write(t, filepath.Join(x.home, "accounts.toml"), "[[account]]\nname = \"max1\"\nplan = \"max\"\ndirs = [\""+x.m1+
		"\"]\n[[account]]\nname = \"max3\"\nplan = \"max\"\ndirs = [\""+x.m3+"\"]\n")
	s := sessionstate.State{SessionID: x.sid, Cwd: "/w/team", Project: "team", Role: "dev", Config: x.m3, Filed: x.m3, Thread: "mcp:th-1"}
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
		t3: t3Mover{home: x.home, wait: time.Second, limit: 4 * time.Second, settle: 3 * time.Second, log: &x.said,
			now:   func() time.Time { return x.clock },
			sleep: func(d time.Duration) { x.clock = x.clock.Add(d) },
			instances: func() (map[string]launch.T3Instance, error) {
				return map[string]launch.T3Instance{"claude-m1": {Home: x.m1, Enabled: true}, "claude-m3": {Home: x.m3, Enabled: true}}, nil
			},
			cli: func(stdin string, args ...string) (string, error) {
				x.calls = append(x.calls, strings.Join(args, " "))
				if args[1] != "show" {
					return "", fmt.Errorf("unexpected t3 %q", args)
				}
				return x.show(), nil
			},
			tell: func(thread, text string) error {
				x.calls = append(x.calls, "tell")
				if x.tellErr != nil {
					return x.tellErr
				}
				x.sent = append(x.sent, thread+" "+text)
				x.toldAt = x.clock
				return nil
			},
			sessions: func() ([]sessionstate.State, error) {
				old := sessionstate.State{SessionID: x.sid, Thread: "mcp:th-1", Config: x.m3, Time: x.clock.Add(-time.Hour),
					PromptTime: x.clock.Add(-time.Hour)}
				if x.lateEnd && !x.toldAt.IsZero() { // the old session's own SessionEnd, stamped after the told moment
					old.Time = x.toldAt.Add(100 * time.Millisecond)
				}
				ss := []sessionstate.State{old}
				if !x.toldAt.IsZero() && x.after != "" {
					in := x.afterIn
					if in == "" {
						in = x.m1
					}
					at := x.toldAt.Add(time.Second)
					if x.lateEnd { // the fresh session's first prompt comes later still: newest by Time is the old one
						at = x.toldAt.Add(50 * time.Millisecond)
					}
					x.sessionReads++
					if x.staleReads >= x.sessionReads { // the old process's late event still shows its folder
						in = x.m3
					}
					ss = append(ss, sessionstate.State{SessionID: x.after, Thread: "mcp:th-1", Config: in, Time: at, PromptTime: at})
					if x.child { // a `claude -p` the told turn ran: filed under the thread, its prompt after the turn's
						ss = append(ss, sessionstate.State{SessionID: "c0c0c0c0-0000-4000-8000-00000000000c", Thread: "mcp:th-1",
							Config: x.m3, Time: at.Add(2 * time.Second), PromptTime: at.Add(2 * time.Second)})
					}
				}
				return ss, nil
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

// show is what `t3 thread show --json` prints for the next state in reads.
func (x *t3MoveRig) show() string {
	st := x.reads[0]
	if len(x.reads) > 1 {
		x.reads = x.reads[1:]
	}
	status, active, jobs := "completed", "null", "[]"
	msgs := `{"role":"user","text":"go"},{"role":"assistant","text":"row done ✅"}`
	switch st {
	case "busy":
		status, active = "running", `"run:7"`
	case "job":
		jobs = `[{"taskId":"b7c1e9f","kind":"command","description":"go test ./..."}]`
	case "hourglass":
		msgs = `{"role":"user","text":"go"},{"role":"assistant","text":"tests run in the background ⏳"}`
	case "failed": // the run died on the account's usage limit: no reply after the message
		status, msgs = "failed", `{"role":"assistant","text":"row done ✅"},{"role":"user","text":"next row"}`
	}
	return fmt.Sprintf(`{"thread":{"threadId":"mcp:th-1","status":%q,"activeRunId":%s,"providerInstanceId":%q,"model":%q,`+
		`"runCount":7,"pendingRequestCount":0,"pendingBackgroundTasks":%s},"messages":[%s]}`, status, active, x.inst, x.model, jobs, msgs)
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
// on that instance, filed on that folder, told once to continue, and seen running the same Claude session after. No
// bus line: nothing had to end.
func TestAnIdleT3ThreadIsSwitchedReadBackAndToldToContinue(t *testing.T) {
	x := newT3MoveRig(t)
	out, err := x.mv.move("team", "dev")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OK team dev T3 thread mcp:th-1 moved max3 -> max1: provider instance claude-m3 -> claude-m1",
		"same Claude session " + x.sid} {
		if !strings.Contains(out, want) {
			t.Errorf("out %q, want %q in it", out, want)
		}
	}
	if len(x.switches) != 1 || x.switches[0] != "mcp:th-1 claude-m1 claude-opus-5-5" {
		t.Errorf("switches %q", x.switches)
	}
	if len(x.sent) != 1 || x.sent[0] != "mcp:th-1 moved to max1, same thread; continue" {
		t.Errorf("sent %q", x.sent)
	}
	if len(x.posts) != 0 {
		t.Errorf("bus lines %q for an idle thread", x.posts)
	}
	if got := x.filed(t); got != x.m1 {
		t.Errorf("filed on %s, want %s", got, x.m1)
	}
	if last := x.calls[len(x.calls)-1]; last != "tell" {
		t.Errorf("last t3 call %q, want the role told after the read-back", last)
	}
	x.neverFresh(t)
}

// A busy thread gets one bus line asking the role to end its turn with nothing running, however many reads it stays
// busy, and is switched only once a read finds it idle.
func TestABusyT3ThreadGetsOneBusLineAndIsSwitchedOnceIdle(t *testing.T) {
	x := newT3MoveRig(t)
	x.reads = []string{"busy", "busy", "busy", "idle"}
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

// What else holds a thread: a background job T3 lists (T3 refuses a switch while one runs; the -move-check hook does not
// read them, so this wait is the only guard), and a last reply ending on ⏳ (its own job runs). Each gets the bus line and
// is waited out.
func TestAT3ThreadWithAJobOrAnHourglassIsWaitedOut(t *testing.T) {
	for st, want := range map[string]string{"job": "background job(s) b7c1e9f (go test ./...)", "hourglass": "ends on ⏳"} {
		t.Run(st, func(t *testing.T) {
			x := newT3MoveRig(t)
			x.reads = []string{st, st, "idle"}
			if _, err := x.mv.move("team", "dev"); err != nil {
				t.Fatal(err)
			}
			if len(x.posts) != 1 || !strings.Contains(x.posts[0], want) || len(x.switches) != 1 {
				t.Errorf("bus lines %q, switches %q, want one line naming %q", x.posts, x.switches, want)
			}
		})
	}
}

// A run that died (here on the account's usage limit) leaves the message it ran for with no reply, and nothing runs:
// the thread is idle for a move, at once and with no bus line, which would only start another run on the spent account
// (review of d53f9fa P2-4).
func TestAT3ThreadWhoseRunFailedIsMovedAtOnce(t *testing.T) {
	x := newT3MoveRig(t)
	x.reads = []string{"failed"}
	if _, err := x.mv.move("team", "dev"); err != nil {
		t.Fatal(err)
	}
	if len(x.posts) != 0 || len(x.switches) != 1 {
		t.Errorf("bus lines %q, switches %q", x.posts, x.switches)
	}
}

// A thread still busy at the time limit fails loudly: the error names the thread, how long it waited, what held it and
// that nothing moved. Nothing is switched, filed or sent.
func TestAT3MoveThatOutwaitsItsLimitFailsLoudlyNamingTheState(t *testing.T) {
	x := newT3MoveRig(t)
	x.reads = []string{"busy"}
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

// An account no row names fails, with the pick's own words, before anything is switched or posted: no guess. (The
// thread is read first: its folder says which persona's rows the pick may take.)
func TestAT3MoveToAnUnknownAccountFailsWithoutAGuess(t *testing.T) {
	x := newT3MoveRig(t)
	x.mv.want = "max9"
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), `no Max row named "max9"`) || !strings.Contains(err.Error(), "nothing moved") {
		t.Errorf("err %v", err)
	}
	if len(x.switches) != 0 || len(x.sent) != 0 || len(x.posts) != 0 || len(x.calls) != 1 {
		t.Errorf("switches %q, sent %q, bus lines %q, t3 %q", x.switches, x.sent, x.posts, x.calls)
	}
}

// The account's folder must be the home of exactly one enabled T3 Claude instance: none (a turned-off one does not
// count), or two, fails and names them. A thread on a turned-off instance still moves off it: that is the one to move.
func TestAT3MoveNeedsExactlyOneEnabledInstanceInTheAccountsFolder(t *testing.T) {
	for name, tc := range map[string]struct {
		instances map[string]launch.T3Instance
		want      string
	}{
		"none":     {map[string]launch.T3Instance{"claude-m3": {Home: "M3", Enabled: true}}, "no enabled T3 Claude provider instance runs in M1 (account max1)"},
		"off":      {map[string]launch.T3Instance{"claude-m3": {Home: "M3", Enabled: true}, "claude-m1": {Home: "M1", Enabled: false}}, "no enabled T3 Claude provider instance runs in M1 (account max1)"},
		"two":      {map[string]launch.T3Instance{"claude-m3": {Home: "M3", Enabled: true}, "claude-a": {Home: "M1", Enabled: true}, "claude-b": {Home: "M1", Enabled: true}}, "T3 provider instances claude-a, claude-b all run in M1 (account max1)"},
		"from off": {map[string]launch.T3Instance{"claude-m3": {Home: "M3", Enabled: false}, "claude-m1": {Home: "M1", Enabled: true}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			x := newT3MoveRig(t)
			all := map[string]launch.T3Instance{}
			for id, in := range tc.instances {
				all[id] = launch.T3Instance{Home: map[string]string{"M1": x.m1, "M3": x.m3}[in.Home], Enabled: in.Enabled}
			}
			x.mv.t3.instances = func() (map[string]launch.T3Instance, error) { return all, nil }
			_, err := x.mv.move("team", "dev")
			if tc.want == "" {
				if err != nil || len(x.switches) != 1 {
					t.Errorf("err %v, switches %q", err, x.switches)
				}
				return
			}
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

// The pick may name a folder by a link to the instance's home (~/.claude-personal is ~/.claude): it is one folder.
func TestAT3MoveFindsTheInstanceThroughALinkedFolder(t *testing.T) {
	x := newT3MoveRig(t)
	link := filepath.Join(t.TempDir(), ".claude-m1-link")
	if err := os.Symlink(x.m1, link); err != nil {
		t.Fatal(err)
	}
	x.mv.pick = func(project, want, config string) (string, string, error) { return "max1", link, nil }
	if _, err := x.mv.move("team", "dev"); err != nil {
		t.Fatal(err)
	}
	if len(x.switches) != 1 || x.switches[0] != "mcp:th-1 claude-m1 claude-opus-5-5" {
		t.Errorf("switches %q", x.switches)
	}
}

// A thread on an instance T3's settings do not list as a Claude instance has no known account to move from.
func TestAT3ThreadOnAnUnknownInstanceIsNotMoved(t *testing.T) {
	x := newT3MoveRig(t)
	x.inst = "claude-gone"
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), `runs on provider instance "claude-gone", which T3's settings list as no Claude instance`) {
		t.Errorf("err %v", err)
	}
	if len(x.switches) != 0 {
		t.Errorf("switches %q", x.switches)
	}
}

// A thread whose model t3 does not print cannot be switched with its model kept: refused, no guess.
func TestAT3ThreadWithNoModelIsNotMoved(t *testing.T) {
	x := newT3MoveRig(t)
	x.model = ""
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "prints no model") || !strings.Contains(err.Error(), "nothing moved") {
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

// A switch that does not read back on the new instance, or with another model, fails loudly; the role is neither filed
// there nor told.
func TestAT3SwitchThatDoesNotReadBackFailsLoudly(t *testing.T) {
	for name, tc := range map[string]struct {
		model, want string
	}{
		"instance": {"", `T3 thread mcp:th-1 runs on provider instance "claude-m3" after the switch, not "claude-m1"`},
		"model":    {"claude-haiku-5-5", `runs model "claude-haiku-5-5", not "claude-opus-5-5"`},
	} {
		t.Run(name, func(t *testing.T) {
			x := newT3MoveRig(t)
			x.mv.t3.switchTo = func(thread, instance, model string) error {
				x.switches = append(x.switches, thread)
				if tc.model != "" {
					x.inst, x.model = instance, tc.model
				}
				return nil
			}
			_, err := x.mv.move("team", "dev")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want %q", err, tc.want)
			}
			if len(x.sent) != 0 || x.filed(t) != x.m3 {
				t.Errorf("sent %q, filed %s", x.sent, x.filed(t))
			}
		})
	}
}

// After the switch the thread's next turn must run the same Claude session. One crius-hook files under another id is a
// fresh session T3 started (11-18: it gets only a summary of the thread): loud, naming both. None seen in the limit is
// "cannot tell", not success. Either way the thread did move and was told: the error says so.
func TestAfterTheSwitchTheSameClaudeSessionMustRunTheThread(t *testing.T) {
	for name, tc := range map[string]struct{ after, want string }{
		"new":  {"9a8b7c6d-0000-4000-8000-000000000009", "runs a new Claude session 9a8b7c6d-0000-4000-8000-000000000009, not 6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"},
		"none": {"", "no turn of T3 thread mcp:th-1 was filed by crius-hook in 3s: cannot tell whether it kept Claude session 6f1c2a9e-3b4d-4e5f-8a7b-9c0d1e2f3a4b"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newT3MoveRig(t)
			x.after = tc.after
			_, err := x.mv.move("team", "dev")
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "moved to max1 and told") {
				t.Errorf("err %v, want %q", err, tc.want)
			}
			if len(x.sent) != 1 || x.filed(t) != x.m1 {
				t.Errorf("sent %q, filed %s", x.sent, x.filed(t))
			}
		})
	}
}

// Review of c41d18c P2-a: crius-hook stamps every event of a session, its SessionEnd too, so a late event of the old
// session after the told moment is not the told turn. Only a prompt submitted at or after it counts: here the fresh
// session's, which must be named.
func TestALateEventOfTheOldSessionIsNotTheToldTurn(t *testing.T) {
	x := newT3MoveRig(t)
	x.after, x.lateEnd = "9a8b7c6d-0000-4000-8000-000000000009", true
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "runs a new Claude session 9a8b7c6d-0000-4000-8000-000000000009") {
		t.Errorf("err %v, want the fresh session named", err)
	}
}

// The told turn must run in the new account's folder: one that ran in another folder is loud, naming both. A record
// that shows the old folder for a while (the old process's late event wrote it; review of b748475 P3-2) is read again
// until the limit.
func TestTheToldTurnMustRunInTheNewFolder(t *testing.T) {
	x := newT3MoveRig(t)
	x.afterIn = x.m3
	_, err := x.mv.move("team", "dev")
	if err == nil || !strings.Contains(err.Error(), "its next turn ran in "+x.m3+", not "+x.m1) {
		t.Errorf("err %v", err)
	}
	x = newT3MoveRig(t)
	x.staleReads = 2
	if _, err := x.mv.move("team", "dev"); err != nil {
		t.Errorf("a record that shows the new folder on its third read: err %v", err)
	}
}

// A `claude -p` the told turn starts is filed under the thread too, with a later prompt: the told turn is the earliest
// prompt after the tell, not the newest (review of b748475 P3-1).
func TestAChildClaudeOfTheToldTurnIsNotTheToldTurn(t *testing.T) {
	x := newT3MoveRig(t)
	x.child = true
	if _, err := x.mv.move("team", "dev"); err != nil {
		t.Errorf("err %v", err)
	}
}

// Telling the role is proved (t3cli.Deliver). A send t3 refused says to send it; one that may have gone says to look at
// the thread first, never to send again blind.
func TestTellingTheRoleSaysWhetherToSendAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		want, nope string
	}{
		"not sent": {fmt.Errorf("t3 thread send mcp:th-1: %w: exit 1", t3cli.ErrNotSent), `send it "moved to max1, same thread; continue"`, "look at"},
		"unproved": {fmt.Errorf("t3 thread send mcp:th-1: %w", t3cli.ErrUnproved), "it may have reached the thread: look at `t3 thread show mcp:th-1`", "send it"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newT3MoveRig(t)
			x.tellErr = tc.err
			_, err := x.mv.move("team", "dev")
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), tc.nope) {
				t.Errorf("err %v, want %q and not %q", err, tc.want, tc.nope)
			}
		})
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
	// a bad line of another role whose name starts the same (team:dev2) is not this role's
	testutil.Write(t, filepath.Join(x.home, "state", "t3-remote-threads"), "team:dev2 mars mcp:th-9\n")
	if _, err = x.mv.move("team", "dev"); err != nil {
		t.Errorf("team:dev2's bad line: err %v", err)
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
		var log strings.Builder
		err := postAsk(home, "team", "dev", "busy: job 5f3a9c1e runs", &log)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("exit %s: err %v, want %q", tc.rc, err, tc.want)
		}
		if tc.rc == "5" && !strings.Contains(log.String(), "bus-post: said this") {
			t.Errorf("exit 5 said %q, want bus-post's words", log.String())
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
