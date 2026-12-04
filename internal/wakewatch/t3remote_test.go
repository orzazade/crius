package wakewatch

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// remoteHome is threadHome with RemoteThreadsFile holding lines.
func remoteHome(t *testing.T, lines string, roles ...string) string {
	t.Helper()
	home := threadHome(t, roles...)
	testutil.Write(t, RemoteThreadsFile(home), lines)
	return home
}

// 11-26: the Quotes lead runs as a T3 thread on the Legion. It sat 2h40 in one silent turn and was found by hand: the
// stall watch reads only the Mac's threads. A thread named in RemoteThreadsFile is read on its own machine and gets the
// same stall rule: an open run with no change for over 90 min wakes Crius once per stall. A role on a WAIT stays quiet.
func TestAStalledT3RunOnAnotherMachineWakesCriusOnce(t *testing.T) {
	home := remoteHome(t, "# who machine thread\nquotes:lead legion mcp:q1\n\nquotes:qa  legion  mcp:q2\nquotes:dev legion mcp:q3\n")
	f := &fake{threads: map[string]T3Thread{
		"legion/mcp:q1": {Status: "running", Active: true, Updated: t0.Add(-100 * time.Minute), LastReply: "running az"},
		"legion/mcp:q2": {Status: "running", Active: true, Updated: t0.Add(-20 * time.Minute)},
		"legion/mcp:q3": {Status: "running", Active: true, Updated: t0.Add(-100 * time.Minute)},
	}}
	testutil.Write(t, filepath.Join(home, "bus", "quotes.log"),
		stamp(t0.Add(-41*time.Minute))+" WAIT quotes:dev -> quotes:lead — waiting for the env004 deploy\n")
	runOnce(t, home, f, t0)
	w := stallWakes(f, "mcp:q1 on legion")
	if len(w) != 1 || !strings.Contains(w[0], "STALL quotes:lead thread mcp:q1 on legion: run open, no change for 100 min") ||
		!strings.Contains(w[0], "Last reply: running az") {
		t.Fatalf("want one stall wake for the Legion thread, got %q (all: %q)", w, f.sent)
	}
	if !slices.Contains(f.read, "legion/mcp:q1") {
		t.Errorf("the thread was not read on the Legion: %q", f.read)
	}
	for _, id := range []string{"mcp:q2", "mcp:q3"} {
		if w := stallWakes(f, id+" on legion"); len(w) != 0 {
			t.Errorf("%s woke Crius: %q", id, w)
		}
	}
	runOnce(t, home, f, t0.Add(5*time.Minute))
	if w := stallWakes(f, "mcp:q1 on legion"); len(w) != 1 {
		t.Fatalf("one stall woke Crius %d times: %q", len(w), w)
	}
}

// The idle rule holds for a thread on another machine too: idle over 10 min with a last reply that waits on someone
// wakes Crius once per idle spell; one that asks the owner (❓) stays quiet.
func TestAnIdleT3ThreadOnAnotherMachineWakesCriusAndAQuestionStaysQuiet(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\nquotes:qa legion mcp:q2\n")
	f := &fake{threads: map[string]T3Thread{
		"legion/mcp:q1": {Status: "completed", Updated: t0.Add(-20 * time.Minute), LastReply: "Waiting for Crius to say go before I build env004."},
		"legion/mcp:q2": {Status: "completed", Updated: t0.Add(-time.Hour), LastReply: "Which tenant do I use? ❓"},
	}}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	w := t3Wakes(f, "mcp:q1")
	if len(w) != 1 || !strings.Contains(w[0], "quotes · lead (T3 thread mcp:q1 on legion) is idle 20 min") ||
		!strings.Contains(w[0], "say go before I build env004") {
		t.Fatalf("want one idle wake for the Legion thread, got %q (all: %q)", w, f.sent)
	}
	if w := t3Wakes(f, "mcp:q2"); len(w) != 0 {
		t.Errorf("a thread that asks the owner woke Crius: %q", w)
	}
}

// "Failed to look" is loud: a line of RemoteThreadsFile that names an unknown machine, a thread id the remote shell could
// misread, a name that could leave the bus folder, a role named twice or too few words is named, and so is a read that
// failed; as every failed look (lookMisses) each is said on the second run in a row, not on the first (an ssh blip fails
// one). A machine whose t3 hangs is not read again on that run, and the Mac's threads are still read.
func TestARemoteThreadLineOrReadFailureIsLoudAndAHungMachineHoldsBackOnlyItself(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\nquotes:qa legion mcp:q4\nquotes:p1 mars mcp:q2\n"+
		"quotes:p2 legion mcp:q3;rm\nquotes:p3\n../x:lead legion mcp:q5\nquotes:qa legion mcp:q6\n", "api")
	f := &fake{remoteErr: map[string]error{"legion": fmt.Errorf("t3 thread show on legion: %w (20s)", ErrT3NoAnswer)},
		threads: map[string]T3Thread{"th-api": {Status: "completed", Updated: t0.Add(-20 * time.Minute), LastReply: longReply}}}
	runOnce(t, home, f, t0)
	if !slices.Contains(f.read, "th-api") || slices.Contains(f.read, "legion/mcp:q4") {
		t.Errorf("want the Mac thread read and the Legion read once: %q", f.read)
	}
	if first := failedLooks(f); len(first) != 0 {
		t.Errorf("a failed look on its first run woke Crius: %q", first)
	}
	runOnce(t, home, f, t0.Add(5*time.Minute))
	all := strings.Join(failedLooks(f), "\n")
	for _, want := range []string{`"mars"`, `"mcp:q3;rm"`, `"quotes:p3"`, `"../x:lead legion mcp:q5"`, "quotes:qa is named on an earlier line too",
		"quotes · lead", "gave no answer", "quotes · qa", "t3 on legion gave no answer for an earlier thread there"} {
		if !strings.Contains(all, want) {
			t.Errorf("failures lack %q: %s", want, all)
		}
	}
	if len(t3Wakes(f, "th-api")) != 1 {
		t.Errorf("the Mac thread was not checked: %q", f.sent)
	}
}

// Review: a hung t3 on the Mac must not hold back the Legion's threads (one hung flag for every machine would).
func TestAHungT3OnTheMacStillReadsTheThreadsOnAnotherMachine(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\n", "api", "ms")
	f := &fake{threadErr: fmt.Errorf("t3 thread show: %w (10s)", ErrT3NoAnswer), threads: map[string]T3Thread{
		"legion/mcp:q1": {Status: "running", Active: true, Updated: t0.Add(-100 * time.Minute)}}}
	runOnce(t, home, f, t0)
	if !slices.Contains(f.read, "legion/mcp:q1") || len(f.read) != 2 {
		t.Errorf("want one Mac read and the Legion thread read: %q", f.read)
	}
	if w := stallWakes(f, "mcp:q1 on legion"); len(w) != 1 {
		t.Errorf("the Legion stall was not said: %q", f.sent)
	}
}

// Review: a read of a thread on another machine that fails once (an ssh blip) is quiet; failed twice in a row it wakes
// Crius and names the count; a good read in between starts the count again.
func TestARemoteReadFailureWakesCriusOnlyOnTheSecondRunInARow(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\n")
	blip := map[string]error{"legion": errors.New("t3 thread show on legion: exit status 255: Connection timed out")}
	good := map[string]T3Thread{"legion/mcp:q1": {Status: "running", Active: true, Updated: t0}}
	f := &fake{remoteErr: blip, threads: good}
	runOnce(t, home, f, t0)
	f.remoteErr = nil
	runOnce(t, home, f, t0.Add(5*time.Minute))
	f.remoteErr = blip
	runOnce(t, home, f, t0.Add(10*time.Minute))
	if h := failedLooks(f); len(h) != 0 {
		t.Fatalf("a failure with a good read between woke Crius: %q", h)
	}
	runOnce(t, home, f, t0.Add(15*time.Minute))
	if h := failedLooks(f); len(h) != 1 || !strings.Contains(h[0], "Connection timed out") || !strings.Contains(h[0], "remove its line from") {
		t.Fatalf("want one failure on the second miss in a row: %q", h)
	}
}

// Review: the shell line that reads a thread on another machine runs the one running t3 serve with its data folder: its
// own --base-dir (either form), else T3CODE_HOME of its environment (12-05: the t3code systemd service has no
// --base-dir), else ~/.t3. It fails loud with no server, two, or an environment it cannot read.
func TestT3RemoteRunsTheServersT3WithItsDataFolder(t *testing.T) {
	bin := t.TempDir()
	proc := t.TempDir() // the box's /proc
	testutil.Write(t, filepath.Join(bin, "t3"), "#!/bin/sh\necho \"t3 $*\"\n")
	if err := os.Chmod(filepath.Join(bin, "t3"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(ps string) (string, error) {
		t.Helper()
		testutil.Write(t, filepath.Join(bin, "ps"), "#!/bin/sh\n"+testutil.FakePS(ps))
		if err := os.Chmod(filepath.Join(bin, "ps"), 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command("bash", "-c", strings.ReplaceAll(T3Remote("mcp:abc-1"), "/proc/", proc+"/"))
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=/home/c"}
		out, err := c.CombinedOutput()
		return strings.ReplaceAll(strings.TrimSpace(string(out)), proc+"/", "/proc/"), err
	}
	t3 := filepath.Join(bin, "t3")
	testutil.Environ(t, proc, 42, "PATH=/usr/bin", "T3CODE_HOME=/home/crius/t3/home", "HOME=/home/crius")
	testutil.Environ(t, proc, 43, "PATH=/usr/bin")
	for ps, want := range map[string]string{
		"41 " + t3 + " serve --host 1.2.3.4 --base-dir /home/a/t3 /work\n40 " + t3 + " __process-launcher\n7 bash -c x\n": "t3 thread show --base-dir /home/a/t3 --json --messages 10 mcp:abc-1",
		"41 " + t3 + " serve --base-dir=/home/b\n":                "t3 thread show --base-dir /home/b --json --messages 10 mcp:abc-1",
		"40 " + t3 + " __service-launcher\n42 " + t3 + " serve\n": "t3 thread show --base-dir /home/crius/t3/home --json --messages 10 mcp:abc-1",
		"42 " + t3 + " serve --base-dir /home/a/t3\n":             "t3 thread show --base-dir /home/a/t3 --json --messages 10 mcp:abc-1",
		"43 " + t3 + " serve --no-browser /work\n":                "t3 thread show --base-dir /home/c/.t3 --json --messages 10 mcp:abc-1",
	} {
		if got, err := run(ps); err != nil || got != want {
			t.Errorf("ps %q: got %q (%v), want %q", ps, got, err, want)
		}
	}
	testutil.Environ(t, proc, 47, "T3CODE_HOME=/home/x", "T3CODE_HOME=/home/y")
	testutil.Put(t, filepath.Join(proc, "48", "environ"), "") // review P2: a dying process's environment reads empty
	for ps, want := range map[string]string{
		"47 " + t3 + " serve\n":                               "the running t3 serve has more than one T3CODE_HOME: /home/x /home/y",
		"48 " + t3 + " serve\n":                               "cannot read /proc/48/environ of the running t3 serve",
		"41 " + t3 + " serve --base-dir t3h\n":                "the running t3 serve's data folder t3h is not an absolute path",
		"7 bash -c x\n":                                       "want one running t3 serve here, found 0",
		"41 " + t3 + " serve\n46 " + t3 + " serve --port 2\n": "want one running t3 serve here, found 2",
		"45 " + t3 + " serve\n":                               "cannot read /proc/45/environ of the running t3 serve",
	} {
		got, err := run(ps)
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 69 || !strings.Contains(got, want) {
			t.Errorf("ps %q: got %q (%v), want exit 69 and %q", ps, got, err, want)
		}
	}
}

// 11-29 (owner: "why quote keeps idle, and you dont notice"): the Quotes lead, a T3 thread on the Legion, ended its turn
// on ⏳ at 12:31 with no background job left to wake it (pendingBackgroundTasks [], no open run) and sat until 14:05.
// Only the Mac's threads were read, so nothing woke Crius. Past the 45 min a ⏳ reply gets, it wakes Crius once.
func TestARemoteThreadIdleOnAWaitReplyWithNothingRunningWakesCrius(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\n")
	f := &fake{threads: map[string]T3Thread{"legion/mcp:q1": {Status: "completed", Run: "run:9", Updated: t0.Add(-50 * time.Minute),
		LastReply: "Pushed b4; waiting for the QA subagent to report. ⏳"}}}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	w := t3Wakes(f, "mcp:q1 on legion")
	if len(w) != 1 || !strings.Contains(w[0], "quotes · lead (T3 thread mcp:q1 on legion) is idle 50 min after a ⏳ reply") ||
		!strings.Contains(w[0], "waiting for the QA subagent to report") {
		t.Fatalf("want one idle wake for the Legion thread, got %q (all: %q)", w, f.sent)
	}
}

// crius-wakewatch t3-remote: the dry run reads each thread there, says what it is and what the watch would say, and
// sends and keeps nothing; a role of a team that is not watched is named as not read.
func TestT3RemoteDrySaysWhatItReadAndWouldSay(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\nfalcon:lead legion mcp:f1\n")
	testutil.Write(t, filepath.Join(home, "wakewatch-projects"), "quotes\n")
	f := &fake{threads: map[string]T3Thread{"legion/mcp:q1": {Status: "completed", Updated: t0.Add(-20 * time.Minute), LastReply: "All done for now. ✅"}}}
	d := f.deps(home, t0)
	d.Thread = nil // the dry run reads no Mac thread
	lines, failed := T3RemoteDry(d)
	all := strings.Join(lines, "\n")
	for _, want := range []string{"mcp:q1 on legion: status completed, no open run, 0 open request(s), 0 background job(s)",
		"falcon:lead mcp:f1 on legion: not read", "would say: quotes · lead (T3 thread mcp:q1 on legion) is idle 20 min"} {
		if !strings.Contains(all, want) {
			t.Errorf("dry run lacks %q:\n%s", want, all)
		}
	}
	if failed || len(f.sent) != 0 {
		t.Errorf("failed %v, sent %q", failed, f.sent)
	}
}

// Review (P3): a builder named in wakewatch-projects that runs on another machine is found there (no "named a builder,
// but" alert), and the dry run, which reads no Mac role, says nothing of the Mac's builders.
func TestARemoteBuilderIsSeenAndTheDryRunLeavesTheMacBuildersAlone(t *testing.T) {
	home := remoteHome(t, "quotes:lead legion mcp:q1\n")
	testutil.Write(t, filepath.Join(home, "wakewatch-projects"), "quotes\nquotes:lead quotes:api\n")
	f := &fake{threads: map[string]T3Thread{"legion/mcp:q1": {Status: "running", Active: true, Updated: t0}}}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	all := strings.Join(failedLooks(f), "\n")
	// the sent text shows the file's name redacted, so match around it
	if strings.Contains(all, "quotes · lead: ") || !strings.Contains(all, "quotes · api: ") || !strings.Contains(all, "named a builder") {
		t.Errorf("want only the Mac builder api named as missing: %s", all)
	}
	d := f.deps(home, t0)
	d.Thread = nil
	lines, failed := T3RemoteDry(d)
	if failed || strings.Contains(strings.Join(lines, "\n"), "named a builder") {
		t.Errorf("the dry run spoke of the Mac's builders (failed %v): %q", failed, lines)
	}
}
