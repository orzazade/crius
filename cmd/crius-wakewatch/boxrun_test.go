package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/wakewatch"
)

// The morning demo: the two 12-04 deaths as recorded (testdata/boxrun-demo: the Legion's failed item 7 run as its T3
// store holds it, the ThinkPad AXI tab's screen and session) print one ALERT each.
func TestBoxRunDemoPrintsTheTwo1204Alerts(t *testing.T) {
	var out strings.Builder
	code := providerCmd([]string{"-fixtures", filepath.Join("testdata", "boxrun-demo")}, &out)
	s := out.String()
	for _, want := range []string{
		`ALERT: T3 thread "Quotes · item 7"`, "on legion: its run failed at",
		"(transport_error: Killed: out of memory.)",
		"ALERT: tab thinkpad axi:lead (Claude Code session 0a0a0a0a-1111-4222-8333-444444444444) died on " +
			`"API Error: Connection lost mid-response. The response above may be incomplete."`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if code != 0 || strings.Count(s, "ALERT: ") != 2 {
		t.Fatalf("exit %d, want 0 and two ALERT lines:\n%s", code, s)
	}
}

// fakeBin writes executable shell scripts into a new folder and gives it.
func fakeBin(t *testing.T, scripts map[string]string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// remoteFailed reads the store of the box's running t3 serve (its --base-dir), else ~/.t3's; no T3 there is no rows; a
// server whose store is missing is loud. The query runs for real through python3's sqlite3 on a store made here.
func TestRemoteFailedReadsTheServersStoreReadOnly(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3 here: the boxes have it")
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3 to make a store with")
	}
	base := t.TempDir()
	db := filepath.Join(base, "userdata", "statev2.sqlite")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	schema := `CREATE TABLE orchestration_v2_projection_threads (thread_id TEXT, title TEXT, project_id TEXT, deleted_at TEXT, archived_at TEXT);
CREATE TABLE orchestration_v2_projection_runs (thread_id TEXT, run_id TEXT, ordinal INT, status TEXT, completed_at TEXT);
CREATE TABLE orchestration_v2_projection_turn_items (thread_id TEXT, run_id TEXT, type TEXT, ordinal INT, payload_json TEXT);
CREATE TABLE projection_projects (project_id TEXT, title TEXT, deleted_at TEXT, archived_at TEXT);
INSERT INTO projection_projects VALUES ('p', 'Quotes', NULL, NULL);
INSERT INTO orchestration_v2_projection_threads VALUES ('t7', 'Quotes · item 7', 'p', NULL, NULL), ('t8', 'fine', 'p', NULL, NULL);
INSERT INTO orchestration_v2_projection_runs VALUES ('t7', 'r3', 3, 'failed', '2026-12-03T23:00:15.241Z'), ('t8', 'r1', 1, 'completed', '2026-12-03T23:00:00Z');
INSERT INTO orchestration_v2_projection_turn_items VALUES ('t7', 'r3', 'error', 9, '{"failure":{"class":"transport_error","message":"Killed: out of memory."}}');`
	if out, err := exec.Command(sqlite, db, schema).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	home := t.TempDir() // no ~/.t3 here
	run := func(ps string) (string, error) {
		t.Helper()
		bin := fakeBin(t, map[string]string{"ps": "cat <<'EOF'\n" + ps + "EOF\n", "id": "echo 501\n"})
		c := exec.Command("bash", "-c", remoteFailed)
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home}
		c.Stdin = strings.NewReader(failedQuery)
		out, err := c.Output()
		if ee, ok := err.(*exec.ExitError); ok {
			out = append(out, ee.Stderr...)
		}
		return strings.TrimSpace(string(out)), err
	}
	got, err := run("/opt/t3 serve --host 1.2.3.4 --base-dir " + base + " /work\n/opt/t3 __launcher\n")
	ths, perr := parseFailedThreads([]byte(got))
	if err != nil || perr != nil || len(ths) != 1 || ths[0].Title != "Quotes · item 7" || ths[0].Message != "Killed: out of memory." ||
		ths[0].Class != "transport_error" || ths[0].Project != "Quotes" {
		t.Fatalf("server's store: %v %v %q %+v", err, perr, got, ths)
	}
	if got, err := run("bash -c x\n"); err != nil || got != "[]" || func() bool { ths, err := parseFailedThreads([]byte(got)); return err != nil || len(ths) != 0 }() {
		t.Errorf("no T3 on the box: %q %v", got, err)
	}
	// T3 down on a box that keeps a store (the Legion's is under ~/t3/home): loud, never "no failed threads"
	down := filepath.Join(home, "t3", "home", "userdata")
	if err := os.MkdirAll(down, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(down, "statev2.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for ps, want := range map[string]string{
		"bash -c x\n":                             "no t3 serve runs here, but a T3 store does: " + filepath.Join(down, "statev2.sqlite"),
		"/opt/t3 serve --base-dir=/nowhere\n":     "t3 serve runs, but /nowhere/userdata/statev2.sqlite is missing",
		"/opt/t3 serve\n/opt/t3 serve --port 2\n": "want at most one running t3 serve here, found 2",
	} {
		got, err := run(ps)
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 69 || !strings.Contains(got, want) {
			t.Errorf("ps %q: got %q (%v), want exit 69 and %q", ps, got, err, want)
		}
	}
}

// tabSessionCmd finds the claude on the tab's terminal, its session file and transcript, and prints what ReadSession
// reads; a claude it cannot follow to its transcript is loud (exit 3).
func TestTabSessionFindsTheTabsClaudeAndItsTranscript(t *testing.T) {
	home := t.TempDir()
	sid := "0a0a0a0a-1111-4222-8333-444444444444"
	for path, body := range map[string]string{
		".claude/sessions/4242.json":                     `{"pid":4242,"sessionId":"` + sid + `","status":"idle"}` + "\n",
		".claude-max3/sessions/77.json":                  `{"pid":77,"sessionId":"other"}`,
		".claude/projects/-home-x-axi/" + sid + ".jsonl": "{\"type\":\"user\"}\n{\"type\":\"assistant\"}\n",
	} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(ps string) (string, error) {
		t.Helper()
		bin := fakeBin(t, map[string]string{
			"tmux": "[ \"$4\" = axi:lead ] && echo /dev/pts/1\n",
			"ps":   "cat <<'EOF'\n" + ps + "EOF\n",
		})
		c := exec.Command("bash", "-c", fmt.Sprintf(tabSessionCmd, "axi:lead", "axi:lead"))
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home}
		out, err := c.CombinedOutput()
		return string(out), err
	}
	got, err := run("  77 pts/0 claude\n 4242 pts/1 claude\n 4300 pts/1 node\n")
	want := `{"pid":4242,"sessionId":"` + sid + `","status":"idle"}` + "\n" + filepath.Join(home, ".claude/projects/-home-x-axi", sid+".jsonl") +
		"\n{\"type\":\"user\"}\n{\"type\":\"assistant\"}\n"
	if err != nil || got != want {
		t.Fatalf("got %q (%v), want %q", got, err, want)
	}
	if look, err := wakewatch.ReadSession(got); err != nil || look.Session != sid || look.Stopped {
		t.Fatalf("read: %+v %v", look, err)
	}
	// no claude on the tab (it exited, or runs under another name): no session, not a failed look
	if got, err := run("  77 pts/0 claude\n"); err != nil || got != "" {
		t.Fatalf("no claude: %q %v", got, err)
	}
	// a line over 200 kB (a pasted image) comes as a cut turn entry, so the answer stays small
	big := filepath.Join(home, ".claude/projects/-home-x-axi", sid+".jsonl")
	if err := os.WriteFile(big, []byte(`{"type":"assistant","isApiErrorMessage":true,"message":{"content":"API Error: x"}}`+"\n"+
		`{"type":"user","message":{"content":"`+strings.Repeat("A", 300000)+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = run(" 4242 pts/1 claude\n")
	look, rerr := wakewatch.ReadSession(got)
	if err != nil || rerr != nil || len(got) > 2000 || !strings.HasSuffix(got, "{\"type\":\"user\",\"cut\":true}\n") || look.Stopped {
		t.Fatalf("big line: %d bytes %v %v %+v", len(got), err, rerr, look)
	}
	// a claude whose session file is gone is a failed look
	if err := os.Remove(filepath.Join(home, ".claude/sessions/4242.json")); err != nil {
		t.Fatal(err)
	}
	got, err = run(" 4242 pts/1 claude\n")
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || !strings.Contains(got, "no session file for claude 4242") {
		t.Fatalf("no session file: %q %v", got, err)
	}
}

// A tab session look that cannot list processes, or finds no terminal for the tab, is a failed look, not "no claude".
func TestTabSessionThatCannotLookIsLoud(t *testing.T) {
	for name, tmux := range map[string]string{"ps fails": "echo /dev/pts/1\n", "no terminal": "exit 0\n"} {
		bin := fakeBin(t, map[string]string{"tmux": tmux, "ps": "exit 1\n"})
		c := exec.Command("bash", "-c", fmt.Sprintf(tabSessionCmd, "axi:lead", "axi:lead"))
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
		out, err := c.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 3 {
			t.Errorf("%s: %q %v, want exit 3", name, out, err)
		}
	}
}
