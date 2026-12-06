package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

const goodEvidence = `item: M3 export button
sha: 71c4164
test: go test ./...
counts: 41 passed, 0 failed
exit: 0
where: branch demo/m3 at 71c4164
readback: git log -1 demo/m3; go test ./... there
extra: unknown keys are fine
`

// gateHome gives a home whose done-gate.projects holds list, a bus log, and the folder for evidence files.
func gateHome(t *testing.T, list string) (home, log string) {
	home, log = setup(t)
	if list != "" {
		testutil.Write(t, filepath.Join(home, "state", "done-gate.projects"), list)
	}
	return home, log
}

// evidence writes an evidence file under home and returns its path.
func evidence(t *testing.T, home, text string) string {
	p := filepath.Join(home, "evidence", "m3.txt")
	testutil.Write(t, p, text)
	return p
}

// wantRefused checks a DONE was refused with exit 2, every one of want in the message, and nothing on the bus.
func wantRefused(t *testing.T, log string, rc int, errs string, want ...string) {
	t.Helper()
	if rc != 2 || busText(t, log) != "" {
		t.Fatalf("want refused (rc 2, empty bus), got rc %d, bus %q, stderr %s", rc, busText(t, log), errs)
	}
	for _, w := range append(want, "bus-post: refused: a DONE from demo needs evidence") {
		if !strings.Contains(errs, w) {
			t.Errorf("refusal lacks %q:\n%s", w, errs)
		}
	}
}

func postDone(t *testing.T, log, from, text string) (int, string) {
	return post(t, at("2026-12-07T10:00"), log, "DONE", from, "demo:lead", text)
}

func TestAGatedDoneWithNoEvidenceIsRefused(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	rc, errs := postDone(t, log, "demo:build", "M3 done · 71c4164")
	wantRefused(t, log, rc, errs, "names no evidence:", "item, sha, test, counts, exit, where, readback")
	if got := busText(t, filepath.Join(home, "logs", "bus-post-refused.log")); !strings.Contains(got, "rc=2 demo:build DONE crius.log — bus-post: refused: a DONE from demo needs evidence") {
		t.Errorf("refusal not logged: %q", got)
	}
}

func TestAGatedDoneWithAMissingEvidenceFileIsRefused(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	p := filepath.Join(home, "evidence", "nope.txt")
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+p)
	wantRefused(t, log, rc, errs, "no evidence file at "+p)
}

func TestAGatedDoneWithARelativeEvidencePathIsRefused(t *testing.T) {
	_, log := gateHome(t, "demo\n")
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: m3.txt")
	wantRefused(t, log, rc, errs, "names no evidence:")
}

func TestAGatedDoneWithAKeyMissingIsRefused(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	text := strings.Replace(goodEvidence, "readback: git log -1 demo/m3; go test ./... there\n", "", 1)
	text = strings.Replace(text, "where: branch demo/m3 at 71c4164", "where:   ", 1)
	p := evidence(t, home, text)
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+p)
	wantRefused(t, log, rc, errs, "lacks where, readback")
}

func TestAGatedDoneWithANonZeroExitIsRefused(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	p := evidence(t, home, strings.Replace(goodEvidence, "exit: 0", "exit: 1", 1))
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+p)
	wantRefused(t, log, rc, errs, "exit is 1, not 0")
}

func TestAGatedDoneWithABadShaIsRefused(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	p := evidence(t, home, strings.Replace(goodEvidence, "sha: 71c4164", "sha: main", 1))
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+p)
	wantRefused(t, log, rc, errs, `sha "main" is not a git sha`)
}

func TestAGatedDoneWithGoodEvidenceIsPosted(t *testing.T) {
	home, log := gateHome(t, "# gated teams\ndemo\n")
	p := evidence(t, home, goodEvidence)
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+p)
	if rc != 0 || !strings.Contains(busText(t, log), " DONE demo:build -> demo:lead — M3 done evidence: "+p) {
		t.Fatal(rc, errs, busText(t, log))
	}
}

func TestAnUngatedDoneWithNoEvidenceIsPosted(t *testing.T) {
	_, log := gateHome(t, "demo\n")
	rc, errs := postDone(t, log, "other:build", "M3 done")
	if rc != 0 || !strings.Contains(busText(t, log), " DONE other:build -> demo:lead — M3 done") {
		t.Fatal(rc, errs, busText(t, log))
	}
}

func TestNoGateListGatesNothing(t *testing.T) {
	_, log := gateHome(t, "")
	rc, errs := postDone(t, log, "demo:build", "M3 done")
	if rc != 0 || !strings.Contains(busText(t, log), " DONE demo:build -> demo:lead — M3 done") {
		t.Fatal(rc, errs, busText(t, log))
	}
}

func TestCommentsInTheGateListGateNothing(t *testing.T) {
	_, log := gateHome(t, "# demo\n  # demo too\nother # demo\n\n")
	rc, errs := postDone(t, log, "demo:build", "M3 done")
	if rc != 0 || !strings.Contains(busText(t, log), " DONE demo:build -> demo:lead — M3 done") {
		t.Fatal(rc, errs, busText(t, log))
	}
	// and "other" after the comment strip is gated
	rc, errs = post(t, at("2026-12-07T10:00"), log, "DONE", "other:build", "demo:lead", "M3 done")
	if rc != 2 || !strings.Contains(errs, "a DONE from other needs evidence") {
		t.Fatal(rc, errs)
	}
}

// Review P2-1: a gate list that exists but cannot be read gates nothing, with one warning; it never blocks DONEs.
func TestAnUnreadableGateListWarnsAndGatesNothing(t *testing.T) {
	home, log := gateHome(t, "")
	if err := os.MkdirAll(filepath.Join(home, "state", "done-gate.projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	rc, errs := postDone(t, log, "demo:build", "M3 done")
	if rc != 0 || !strings.Contains(busText(t, log), " DONE demo:build -> demo:lead — M3 done") {
		t.Fatal(rc, errs, busText(t, log))
	}
	if strings.Count(errs, "bus-post: warning: could not read the DONE gate list") != 1 {
		t.Fatalf("want one warning, got:\n%s", errs)
	}
}

// Review P3: gate list entries are matched in any case.
func TestAGateListEntryInUpperCaseGates(t *testing.T) {
	_, log := gateHome(t, "Demo\n")
	rc, errs := postDone(t, log, "demo:build", "M3 done")
	wantRefused(t, log, rc, errs, "names no evidence:")
}

// Review P3: an evidence path written in prose keeps no trailing ")", ".", "," or ";".
func TestAnEvidencePathEndingASentenceIsRead(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	p := evidence(t, home, goodEvidence)
	rc, errs := postDone(t, log, "demo:build", "M3 done (see evidence: "+p+").")
	if rc != 0 {
		t.Fatal(rc, errs)
	}
}

// Review P3: the evidence must be a regular file, read no further than 64 KB.
func TestEvidenceMustBeASmallRegularFile(t *testing.T) {
	home, log := gateHome(t, "demo\n")
	dir := filepath.Join(home, "evidence", "dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rc, errs := postDone(t, log, "demo:build", "M3 done evidence: "+dir)
	wantRefused(t, log, rc, errs, dir+" is not a regular file")

	p := evidence(t, home, strings.Repeat("filler line\n", 64<<10/12+1)+goodEvidence)
	rc, errs = postDone(t, log, "demo:build", "M3 done evidence: "+p)
	wantRefused(t, log, rc, errs, "lacks item, sha, test, counts, exit, where, readback")
}

// Re-check P3: a gate list that is a FIFO (or any non-regular file) warns and gates nothing; it never hangs bus-post.
func TestAFIFOGateListWarnsAndNeverHangs(t *testing.T) {
	home, log := gateHome(t, "")
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(home, "state", "done-gate.projects"), 0o600); err != nil {
		t.Fatal(err)
	}
	type res struct {
		rc   int
		errs string
	}
	done := make(chan res, 1)
	go func() {
		rc, errs := postDone(t, log, "demo:build", "M3 done")
		done <- res{rc, errs}
	}()
	select {
	case r := <-done:
		if r.rc != 0 || strings.Count(r.errs, "bus-post: warning: could not read the DONE gate list") != 1 ||
			!strings.Contains(r.errs, "is not a regular file") {
			t.Fatalf("want rc 0 and one not-a-regular-file warning, got rc %d:\n%s", r.rc, r.errs)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bus-post hung opening a FIFO gate list")
	}
}

// Follow-up P3-1: the gate list is read like the evidence file, no further than 64 KB.
func TestTheGateListIsReadNoFurtherThan64KB(t *testing.T) {
	_, log := gateHome(t, strings.Repeat("# filler line\n", 64<<10/14+1)+"demo\n")
	rc, errs := postDone(t, log, "demo:build", "M3 done")
	if rc != 0 || !strings.Contains(busText(t, log), " DONE demo:build -> demo:lead — M3 done") {
		t.Fatalf("a name past 64 KB of the gate list must not gate: rc %d, %s", rc, errs)
	}
}
