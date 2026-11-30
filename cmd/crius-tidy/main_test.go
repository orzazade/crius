package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 31, 4, 30, 0, 0, time.Local)

// clone makes an empty copy folder last changed age ago.
func clone(t *testing.T, root, name string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(filepath.Join(root, name), at, at); err != nil {
		t.Fatal(err)
	}
}

func noChrome() ([]byte, error) { return []byte("Sat Oct 31 00:22:16 2026     /bin/zsh\n"), nil }

// A clean run says what it removed and what the disk got back; a cleanup that fails, or cannot tell which copies a
// running Chrome uses, removes nothing it was not sure of, says so in its log and on Crius's bus, and exits 1.
func TestARunSaysWhatItFreedAndAFailureAlertsCrius(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "bus"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "X")
	for i, age := range []time.Duration{5, 4, 3, 2} {
		clone(t, root, "code_sign_clone."+string(rune('a'+i)), age*24*time.Hour)
	}
	var out bytes.Buffer
	if rc := run(home, root, now, func() ([]byte, error) { return nil, errors.New("exit status 1") }, &out); rc != 1 ||
		!strings.Contains(out.String(), "removed 0, kept 0") || !strings.Contains(out.String(), "crius-tidy: ps: exit status 1") {
		t.Fatalf("rc %d: %s", rc, out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "code_sign_clone.a")); err != nil {
		t.Fatal("removed with no ps:", err)
	}
	out.Reset()
	if rc := run(home, root, now, noChrome, &out); rc != 0 || !strings.Contains(out.String(), "removed 1, kept 3, they held 0.0 GB, disk free ") {
		t.Fatalf("rc %d: %s", rc, out.String())
	}
	if err := os.Chmod(root, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(root, 0o700) })
	out.Reset()
	if rc := run(home, root, now, noChrome, &out); rc != 1 || !strings.Contains(out.String(), "crius-tidy: open "+root) {
		t.Fatalf("rc %d: %s", rc, out.String())
	}
	bus, err := os.ReadFile(filepath.Join(home, "bus", "crius.log"))
	if err != nil || strings.Count(string(bus), "ALERT crius:watchdog -> crius — crius-tidy: the Chrome clone cleanup failed: ") != 2 ||
		!strings.Contains(string(bus), "failed: open "+root) {
		t.Fatalf("bus %q %v", bus, err)
	}
}

// The daily run sweeps idle session scratchpads and names the ones it held; an lsof that fails removes nothing and
// alerts Crius.
func TestScratchSweepSaysWhatItRemovedAndHeld(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "bus"), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "claude-501")
	const old, busy = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	clone(t, root, "-p/"+old, 5*24*time.Hour)
	clone(t, root, "-p/"+busy, 5*24*time.Hour)
	lsof := func() ([]byte, error) { return []byte("p9\nfcwd\nn" + filepath.Join(root, "-p", busy) + "\n"), nil }
	var out bytes.Buffer
	if rc := runScratch(home, root, now, func() ([]byte, error) { return nil, errors.New("exit status 1") }, false, &out); rc != 1 ||
		!strings.Contains(out.String(), "crius-tidy: lsof: exit status 1") {
		t.Fatalf("rc %d: %s", rc, out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "-p", old)); err != nil {
		t.Fatal("removed with no lsof:", err)
	}
	out.Reset()
	if rc := runScratch(home, root, now, lsof, false, &out); rc != 0 ||
		!strings.Contains(out.String(), "scratchpads: removed 1, held 1, kept 0 changed within 72 h") ||
		!strings.Contains(out.String(), "held "+filepath.Join(root, "-p", busy)+": a process works in it") {
		t.Fatalf("rc %d: %s", rc, out.String())
	}
	bus, err := os.ReadFile(filepath.Join(home, "bus", "crius.log"))
	if err != nil || !strings.Contains(string(bus), "crius-tidy: the scratchpad cleanup failed: lsof: exit status 1") {
		t.Fatalf("bus %q %v", bus, err)
	}
}

// -history appends a header once, then one line per run whose growth column compares with the run before.
func TestHistoryAppendsALinePerRun(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "state", "crius"), 0o700); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(home, "a")
	if err := os.MkdirAll(a, 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if rc := history(home, []string{a}, now, &out); rc != 0 {
		t.Fatalf("rc %d %s", rc, out.String())
	}
	if err := os.WriteFile(filepath.Join(a, "f"), make([]byte, 300_000_000), 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := history(home, []string{a}, now.Add(time.Hour), &out); rc != 0 {
		t.Fatalf("rc %d %s", rc, out.String())
	}
	b, err := os.ReadFile(filepath.Join(home, "state", "crius", "disk-history.tsv"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if err != nil || len(lines) != 3 || !strings.HasPrefix(lines[0], "time\tfree_gb\t") ||
		!strings.HasSuffix(lines[1], " "+a+" (new)") || !strings.HasSuffix(lines[2], "0.3 "+a+" (+0.3)") {
		t.Fatalf("%q %v", b, err)
	}
}
