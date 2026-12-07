package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// B8 review P3: the week comparison is used up by a saved report of this ISO week that shows it, not by the date of
// the last report: a manual report earlier in the week that did not compare leaves it for the next one.
func TestComparedWeekIsReadFromThisWeeksSavedReports(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	monday := time.Date(2026, 12, 7, 18, 0, 0, 0, time.Local)
	write("2026-12-06-1800.md", "# Goal report\n\n## Scoreboard (last week 2026-W48; in brackets the average of 2026-W44 to 2026-W47)\n")
	write("2026-12-07-0730.md", "# Goal report\n\n## Scoreboard (2026-W50 so far; teams with bus lines this or last week)\n")
	if w, err := comparedWeek(dir, monday); err != nil || w != "" {
		t.Fatalf("only last week's comparison and a manual report: got %q, %v; want none", w, err)
	}
	write("2026-12-07-0900.md", "# Goal report\n\n## Scoreboard (last week 2026-W49; in brackets the average of 2026-W45 to 2026-W48)\n")
	write("2026-12-07-1000.md", "# Goal report\n\n## Scoreboard (2026-W50 so far; teams with bus lines this or last week)\n")
	if w, err := comparedWeek(dir, monday); err != nil || w != "2026-W49" {
		t.Fatalf("got %q, %v; want 2026-W49 from the 09:00 report", w, err)
	}
	if w, err := comparedWeek(filepath.Join(dir, "none"), monday); err != nil || w != "" {
		t.Fatalf("no saved reports: got %q, %v", w, err)
	}
}
