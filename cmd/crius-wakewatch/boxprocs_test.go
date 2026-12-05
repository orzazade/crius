package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/wakewatch"
)

// What BoxProcs prints on the Legion (12-05 shape): the ps lines, the mark, then the processes whose environment names a
// thread. Each gets its thread; the T3 server, whose environment names none, gets none.
func TestParseBoxProcsGivesEachProcessItsThread(t *testing.T) {
	now := time.Date(2026, 12, 5, 23, 54, 0, 0, time.UTC)
	out := "      1       0 25-06:09:20 00:01:02 /sbin/init\n" +
		" 188618       1    01:52:00 00:00:40 /home/crius/t3/home/runtime/versions/0.1.13/t3 serve\n" +
		" 548524  188618       10:23 00:00:09 /home/crius/.nvm/versions/node/v24.21.0/bin/claude --output-format stream-json\n" +
		" 559932  548524       01:00 00:00:00 /bin/bash -c source /home/crius/.claude-work-max1/shell-snapshots/snapshot-bash-1.sh\n" +
		wakewatch.BoxProcsMark + "\n548524 mcp:9d9c9d05-8f7e-4926-96e9-900faab289d6\n559932 mcp:9d9c9d05-8f7e-4926-96e9-900faab289d6\n"
	ps, err := parseBoxProcs(out, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for _, p := range ps {
		got[p.PID] = p.Thread
	}
	want := map[int]string{1: "", 188618: "", 548524: "mcp:9d9c9d05-8f7e-4926-96e9-900faab289d6", 559932: "mcp:9d9c9d05-8f7e-4926-96e9-900faab289d6"}
	for pid, th := range want {
		if g, ok := got[pid]; !ok || g != th {
			t.Errorf("pid %d: thread %q (listed %v), want %q", pid, g, ok, th)
		}
	}
	if len(ps) != 4 || !ps[2].Start.Equal(now.Add(-10*time.Minute-23*time.Second)) || ps[1].PPID != 1 {
		t.Errorf("ps lines not read as ps: %+v", ps)
	}
	if ps, err := parseBoxProcs(strings.SplitAfter(out, wakewatch.BoxProcsMark)[0], now); err != nil || len(ps) != 4 || ps[2].Thread != "" {
		t.Errorf("no thread lines after the mark: %v %+v", err, ps)
	}
}

// Output it cannot read is an error, never a box with no thread on it.
func TestParseBoxProcsFailsLoud(t *testing.T) {
	now := time.Now()
	for name, out := range map[string]string{
		"no mark":       "  1 0 01:00 00:00:00 /sbin/init\n",
		"bad ps":        "x 0 01:00 00:00:00 /sbin/init\n" + wakewatch.BoxProcsMark + "\n",
		"bad thread":    "  1 0 01:00 00:00:00 /sbin/init\n" + wakewatch.BoxProcsMark + "\nmcp:x 1\n",
		"thread no pid": "  1 0 01:00 00:00:00 /sbin/init\n" + wakewatch.BoxProcsMark + "\n548524\n",
		"no ps at all":  "",
	} {
		if ps, err := parseBoxProcs(out, now); err == nil {
			t.Errorf("%s: no error, got %+v", name, ps)
		}
	}
}

// BoxProcs runs as a shell line here too: it lists this test's own process, and on Linux (a box) a child started with
// T3CODE_THREAD_ID is named with its thread.
func TestBoxProcsShellListsProcessesAndTheirThread(t *testing.T) {
	sleep := exec.Command("sleep", "30")
	sleep.Env = append(os.Environ(), "T3CODE_THREAD_ID=mcp:box-test")
	if err := sleep.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sleep.Process.Kill(); _ = sleep.Wait() }()
	b, err := exec.Command("/bin/sh", "-c", wakewatch.BoxProcs).Output()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	ps, err := parseBoxProcs(string(b), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var self, child *wakewatch.Proc
	for i := range ps {
		switch ps[i].PID {
		case os.Getpid():
			self = &ps[i]
		case sleep.Process.Pid:
			child = &ps[i]
		}
	}
	if self == nil || child == nil {
		t.Fatalf("this test (%d) or its child (%d) not listed in %d processes", os.Getpid(), sleep.Process.Pid, len(ps))
	}
	want := "" // macOS has no /proc: the loop names nothing
	if runtime.GOOS == "linux" {
		want = "mcp:box-test"
	}
	if child.Thread != want || self.Thread != "" {
		t.Errorf("child thread %q (want %q), own %q", child.Thread, want, self.Thread)
	}
}

// "<pid> -" is an environment BoxProcs could not read: the process is marked, never read as one with no thread.
func TestParseBoxProcsMarksAnUnreadableEnvironment(t *testing.T) {
	ps, err := parseBoxProcs("  7 1 01:00 00:00:00 claude\n  8 1 01:00 00:00:00 sh\n"+wakewatch.BoxProcsMark+"\n7 -\n", time.Now())
	if err != nil || len(ps) != 2 || !ps[0].EnvUnread || ps[0].Thread != "" || ps[1].EnvUnread {
		t.Fatalf("%v %+v", err, ps)
	}
}
