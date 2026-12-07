package crius

import (
	"os/exec"
	"strings"
	"testing"
)

// bin/box-never-sleep changes a Linux team box (masks its sleep targets), and its undo must put back exactly the state
// before apply. Its shell suite fakes systemctl and sudo, so it runs on the Mac and in every go test ./....
func TestBoxNeverSleepSuite(t *testing.T) {
	res, err := exec.Command("bash", "bin/test/box-never-sleep/test-box-never-sleep.sh").CombinedOutput()
	last := strings.TrimSpace(string(res))
	if i := strings.LastIndex(last, "\n"); i >= 0 {
		last = last[i+1:]
	}
	if err != nil || !strings.HasPrefix(last, "box-never-sleep: ") || !strings.HasSuffix(last, " passed, 0 failed") {
		t.Fatalf("box-never-sleep suite: %v:\n%s", err, res)
	}
}
