package wakewatch

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// 12-05 (FU-REMOTE-WAIT-HOLD): quotes:m1, a T3 thread on the Legion, woke Crius 3 times in one evening (17:4x, 22:2x,
// 23:4x) as "idle N min after a ⏳ reply … its job may be gone. Not held as waiting: it runs on legion, whose processes
// the Mac does not read". Each time it was fine: its build and test run went on as a Bash task under its claude on the
// Legion, or its bus waiter there waited on env004. The Mac's process list holds neither, so the hold was never asked.
// On a box T3 starts each thread's claude with T3CODE_THREAD_ID in its environment and the claude's children inherit
// it; the box's own process list (RemoteProcs) finds the thread's claude, and the same hold as on the Mac reads it.
// These fixtures are made in the shape of the Legion's process tree at 23:54 on 12-05.

// boxFake is quotes:m1's thread on the Legion, idle `idle` on reply with no T3 background job, and the Legion's
// processes: its T3 server, m1's claude (pid 548524) and its stdin watchdog, plus kids under that claude.
func boxFake(reply string, idle time.Duration, kids ...Proc) *fake {
	ps := []Proc{
		{PID: 1, PPID: 0, Command: "/sbin/init"},
		{PID: 188618, PPID: 1, Command: "/home/crius/t3/home/runtime/versions/0.1.13/t3 serve"},
		{PID: 548524, PPID: 188618, Thread: "mcp:m1", Command: "/home/crius/.nvm/versions/node/v24.21.0/bin/claude --output-format stream-json --verbose --input-format stream-json --resume=a6d480ac"},
		{PID: 548525, PPID: 548524, Thread: "mcp:m1", Command: "/bin/sh -c read -r _ <&4 || exit 1 exec 4<&- { trap '' TERM; read -r _ <&3; kill -TERM 0; }"},
		// another thread's claude on the box, with a job of its own: it holds nothing for m1
		{PID: 700, PPID: 188618, Thread: "mcp:other", Command: "/home/crius/.nvm/versions/node/v24.21.0/bin/claude --output-format stream-json"},
		{PID: 701, PPID: 700, Thread: "mcp:other", Start: t0.Add(-time.Hour), Command: "/bin/bash -c source /home/crius/.claude-work-max2/shell-snapshots/snapshot-bash-2.sh 2>/dev/null || true && eval 'sleep 9000' < /dev/null"},
	}
	return &fake{
		threads:  map[string]T3Thread{"legion/mcp:m1": {Status: "completed", Run: "run:7", Updated: t0.Add(-idle), LastReply: reply}},
		boxProcs: map[string][]Proc{"legion": append(ps, kids...)},
	}
}

// boxJob is m1's build and test run as a Bash task under its claude on the Legion, as at 23:53 on 12-05.
var boxJob = []Proc{
	{PID: 559932, PPID: 548524, Thread: "mcp:m1", Start: t0.Add(-55 * time.Minute), Command: "/bin/bash -c source /home/crius/.claude-work-max1/shell-snapshots/snapshot-bash-1796499829765-vfq5l3.sh 2>/dev/null || true && eval 'bun scripts/heavy.ts api 6' < /dev/null"},
	{PID: 584205, PPID: 559932, Thread: "mcp:m1", Start: t0.Add(-55 * time.Minute), Command: "bun /Users/x/svc_quote/channels/poc/ui-app/scripts/heavy.ts api 6"},
}

// boxWaiter is m1's bus waiter under its claude on the Legion.
var boxWaiter = []Proc{
	{PID: 560001, PPID: 548524, Thread: "mcp:m1", Start: t0.Add(-52 * time.Minute), Command: "/bin/bash -c source /home/crius/.claude-work-max1/shell-snapshots/snapshot-bash-1.sh 2>/dev/null || true && eval 'bash /h/skills/team-wait.sh --mode member --role m1'"},
	{PID: 560002, PPID: 560001, Thread: "mcp:m1", Start: t0.Add(-52 * time.Minute), Command: "bash /h/skills/team-wait.sh --mode member --role m1 --alias quotes:m1 --boss quotes:lead /h/.crius/bus/quotes.log"},
}

const m1Reply = "Pushed m1-r4. Waiting on the build and test run (background job), then env004 (Monday 05:03Z at the latest). ⏳"

// The red case: a box thread on ⏳ whose own Bash job runs under its claude on the box is waiting, not idle.
func TestABoxThreadOnWaitWithItsOwnJobLiveOnTheBoxIsHeld(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake(m1Reply, 50*time.Minute, boxJob...)
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	if w := t3Wakes(f, "mcp:m1"); len(w) != 0 {
		t.Fatalf("a box thread with its own job live on the box woke Crius: %q", w)
	}
	if fl := failedLooks(f); len(fl) != 0 {
		t.Fatalf("a failed look: %q", fl)
	}
	if !slices.Contains(f.read, "legion/ps") {
		t.Errorf("the Legion's processes were not read: %q", f.read)
	}
}

// A live bus waiter under the box thread's claude holds it as on the Mac; one that says it has nothing to do is said
// once as IDLE on purpose, as on the Mac, never as a job that may be gone.
func TestABoxThreadOnWaitWithItsBusWaiterLiveOnTheBoxIsHeld(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake("Posted m1-r4 to the lead. ⏳ waiting on the bus for the lead's next word (waiter pid 560002)", 50*time.Minute, boxWaiter...)
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	if w := t3Wakes(f, "mcp:m1"); len(w) != 0 {
		t.Fatalf("a box thread with its bus waiter live on the box woke Crius: %q", w)
	}
	home = remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f = boxFake("Blocked on env004: nothing to do until it is back. ⏳ waiting on the bus (waiter pid 560002)", 50*time.Minute, boxWaiter...)
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	if w := t3Wakes(f, "mcp:m1"); len(w) != 1 || !strings.Contains(w[0], "is IDLE, waiting on purpose") ||
		!strings.Contains(w[0], "team-wait.sh (pid 560002)") || strings.Contains(w[0], "may be gone") {
		t.Fatalf("want one IDLE on purpose line naming the box waiter, got %q", w)
	}
}

// Past t3WaitingFor the hold ends in one line that names what it waits on, as on the Mac.
func TestABoxThreadHeldOnItsJobPastTheCeilingSaysWhatItWaitsOn(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake(m1Reply, 2*time.Hour+10*time.Minute, boxJob...)
	runOnce(t, home, f, t0)
	w := t3Wakes(f, "mcp:m1")
	if len(w) != 1 || !strings.Contains(w[0], "WAITING ON its own background job (pid 559932)") ||
		!strings.Contains(w[0], "heavy.ts api 6") || strings.Contains(w[0], "may be gone") {
		t.Fatalf("want one WAITING ON line naming the box job, got %q (all: %q)", w, f.sent)
	}
}

// A real dead job still wakes Crius: the thread's claude runs no job and no waiter (another thread's job on the box does
// not count), or no claude of the thread runs on the box at all.
func TestABoxThreadWhoseJobIsGoneStillWakesCrius(t *testing.T) {
	for _, c := range []struct {
		name string
		drop bool // no claude of m1 on the box
		want string
	}{
		{"claude runs nothing", false, "no bus waiter runs under its claude"},
		{"no claude", true, "no live claude of it was found on legion"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
			f := boxFake(m1Reply, 50*time.Minute)
			if c.drop {
				f.boxProcs["legion"] = slices.DeleteFunc(f.boxProcs["legion"], func(p Proc) bool { return p.Thread == "mcp:m1" })
			}
			runOnce(t, home, f, t0)
			w := t3Wakes(f, "mcp:m1")
			if len(w) != 1 || !strings.Contains(w[0], "its job may be gone") || !strings.Contains(w[0], c.want) {
				t.Fatalf("want one 'job may be gone' wake saying %q, got %q (all: %q)", c.want, w, f.sent)
			}
		})
	}
}

// A box whose processes cannot be read is a loud failed look of its own (said on the second run in a row, as every
// failed look), never a hold and never a "job may be gone" guess.
func TestABoxProcessReadFailureIsLoudNotAHold(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake(m1Reply, 50*time.Minute, boxJob...)
	f.boxErr = map[string]error{"legion": errors.New("ssh: connect to host 100.109.19.101 port 22: Connection refused")}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	all := strings.Join(failedLooks(f), "\n")
	if !strings.Contains(all, "could not read legion thread mcp:m1: ssh: connect to host 100.109.19.101 port 22: Connection refused") {
		t.Fatalf("want a loud failed look naming the box read, got %q (all: %q)", all, f.sent)
	}
	if w := t3Wakes(f, "may be gone"); len(w) != 0 {
		t.Errorf("a failed box read was said as a job that may be gone: %q", w)
	}
}

// A box thread on ❓ waits on the owner: quiet, and the box is not read for it.
func TestABoxThreadOnAQuestionStaysQuietAndIsNotReadForProcesses(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake("Which env do I use, env004 or env020? ❓", 3*time.Hour)
	runOnce(t, home, f, t0)
	if w := t3Wakes(f, "mcp:m1"); len(w) != 0 || slices.Contains(f.read, "legion/ps") {
		t.Fatalf("a box thread on ❓ woke Crius or was read for processes: %q, reads %q", w, f.read)
	}
}

// crius-wakewatch t3-remote says, for a box thread on ⏳, what the box's processes say whatever its idle time: held and
// on what, not held and why, or the box read that failed (a failed dry run).
func TestT3RemoteDrySaysTheBoxHold(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake(m1Reply, 3*time.Minute, boxJob...)
	lines, failed := T3RemoteDry(f.deps(home, t0))
	all := strings.Join(lines, "\n")
	if failed || !strings.Contains(all, "mcp:m1 on legion: box hold: held: WAITING ON its own background job (pid 559932) (a Bash task under its claude on legion: bun scripts/heavy.ts api 6)") {
		t.Fatalf("want the hold line, got failed=%v:\n%s", failed, all)
	}
	f = boxFake(m1Reply, 3*time.Minute)
	lines, failed = T3RemoteDry(f.deps(home, t0))
	if all = strings.Join(lines, "\n"); failed || !strings.Contains(all, "mcp:m1 on legion: box hold: not held: no bus waiter runs under its claude") {
		t.Fatalf("want the not-held line, got failed=%v:\n%s", failed, all)
	}
	f.boxErr = map[string]error{"legion": errors.New("ssh: Connection refused")}
	lines, failed = T3RemoteDry(f.deps(home, t0))
	if all = strings.Join(lines, "\n"); !failed || !strings.Contains(all, "mcp:m1 on legion: box hold: could not read legion thread mcp:m1: ssh: Connection refused") {
		t.Fatalf("want a failed dry run naming the box read, got failed=%v:\n%s", failed, all)
	}
}

// Review P1-1: when m1's claude dies, its waiter's shell is left to init and still names the thread; it is no claude, so
// the thread is not held and Crius hears its job may be gone.
func TestABoxWaiterLeftByADeadClaudeHoldsNothing(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	orphan := slices.Clone(boxWaiter)
	orphan[0].PPID = 1
	f := boxFake("Posted m1-r4 to the lead. ⏳ waiting on the bus for the lead's next word (waiter pid 560002)", 50*time.Minute, orphan...)
	f.boxProcs["legion"] = slices.DeleteFunc(f.boxProcs["legion"], func(p Proc) bool { return p.PID == 548524 || p.PID == 548525 })
	runOnce(t, home, f, t0)
	w := t3Wakes(f, "mcp:m1")
	if len(w) != 1 || !strings.Contains(w[0], "its job may be gone") || !strings.Contains(w[0], "no live claude of it was found on legion") {
		t.Fatalf("want one 'job may be gone' wake, got %q (all: %q)", w, f.sent)
	}
}

// Review P2-1: with its waiter live, a line to it that its waiter should have woken it for ends the hold, as on the Mac,
// even while a Bash task of its own runs on the box.
func TestABoxJobDoesNotHoldAThreadItsWaiterFailedToWake(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake("Posted m1-r4 to the lead. ⏳ waiting on the bus for the lead's next word (waiter pid 560002)", 50*time.Minute,
		append(slices.Clone(boxWaiter), boxJob...)...)
	testutil.Write(t, filepath.Join(home, "bus", "quotes.log"), stamp(t0.Add(-40*time.Minute))+" READY quotes:lead -> quotes:m1 — m1-r5 is yours\n")
	runOnce(t, home, f, t0)
	w := t3Wakes(f, "mcp:m1")
	if len(w) != 1 || !strings.Contains(w[0], "its job may be gone") || !strings.Contains(w[0], "its waiter has not moved it") {
		t.Fatalf("want one 'job may be gone' wake naming the line its waiter slept through, got %q (all: %q)", w, f.sent)
	}
}

// Review P2-2: a claude started by t3 serve whose environment cannot be read (the ssh user is not the T3 user) is a
// failed look, never "no live claude of it".
func TestABoxEnvironmentThatCannotBeReadIsLoud(t *testing.T) {
	home := remoteHome(t, "quotes:m1 legion mcp:m1\n")
	f := boxFake(m1Reply, 50*time.Minute, boxJob...)
	for i, p := range f.boxProcs["legion"] {
		if p.Thread != "" {
			f.boxProcs["legion"][i].Thread, f.boxProcs["legion"][i].EnvUnread = "", true
		}
	}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	all := strings.Join(failedLooks(f), "\n")
	if !strings.Contains(all, "could not read legion thread mcp:m1: the environment of pid 548524") {
		t.Fatalf("want a loud failed look naming the unreadable claude, got %q (all: %q)", all, f.sent)
	}
	if w := t3Wakes(f, "may be gone"); len(w) != 0 {
		t.Errorf("an unreadable environment was said as a job that may be gone: %q", w)
	}
}
