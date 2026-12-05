package ownerqueue

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 12-06: a UTC time formatted as a stamp read 4 h early on the Mac and held a new ask by a closed row. Every queue time
// goes through localStamp; this fails when a file of the package formats one any other way.
func TestEveryQueueTimeIsFormattedInLocalTime(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source read: %v", err)
	}
	found := false
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n := strings.Count(string(b), "Format(stamp)")
		if strings.Contains(string(b), "func localStamp(") {
			found = true
			n-- // its own
		}
		if n != 0 {
			t.Errorf("%s formats a time as a stamp %d time(s) without localStamp", f, n)
		}
	}
	if !found {
		t.Fatal("localStamp not found: the check looked at nothing")
	}
	saved := time.Local
	time.Local = time.FixedZone("+04", 4*60*60)
	defer func() { time.Local = saved }()
	if got := localStamp(time.Date(2026, 12, 5, 20, 28, 0, 0, time.UTC)); got != "2026-12-06T00:28" {
		t.Errorf("localStamp = %s, want 2026-12-06T00:28", got)
	}
}
