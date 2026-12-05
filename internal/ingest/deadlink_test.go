package ingest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/testutil"
)

// 12-06: Claude Code's retention (cleanupPeriodDays 14) deleted a transcript in one account folder while another
// account folder still held a link to it (a session moved between accounts is a link). Every run then said partial on
// that link, and the watchdog raised "ingest heartbeat old". A link whose transcript is gone is counted and named in
// the warnings, never partial; the other transcripts are still read.
func TestALinkToADeletedTranscriptIsCountedNotPartial(t *testing.T) {
	x := newIC(t, cfg{})
	testutil.Write(t, x.tx, lines(prompt("p1", "2026-12-05T10:00:00Z", "hi", "", "/work/demo")))
	dir := filepath.Join(x.work, "-work-demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(x.personal, "-work-demo", "99999999-2222-3333-4444-555555555555.jsonl")
	link := filepath.Join(dir, filepath.Base(gone))
	if err := os.Symlink(gone, link); err != nil {
		t.Fatal(err)
	}
	st := x.run()
	if st.Status != "complete" {
		t.Fatalf("a link to a deleted transcript made the run %s: %q", st.Status, st.PartialBecause)
	}
	if st.DeadLinks != 1 {
		t.Fatalf("want 1 dead link counted, got %d", st.DeadLinks)
	}
	if st.SessionsTouched < 1 {
		t.Fatalf("the live transcript was not read: sessions=%d", st.SessionsTouched)
	}
	named := false
	for _, w := range st.Warnings {
		named = named || (strings.Contains(w, link) && strings.Contains(w, "no longer exists"))
	}
	if !named {
		t.Fatalf("no warning names the dead link %s: %q", link, st.Warnings)
	}
}

// Review 12-06: a link whose target folder is gone too (an account folder renamed or moved) is not retention, and
// must not pass as a clean run.
func TestALinkIntoAMissingFolderStaysPartial(t *testing.T) {
	x := newIC(t, cfg{})
	testutil.Write(t, x.tx, lines(prompt("p1", "2026-12-05T10:00:00Z", "hi", "", "/work/demo")))
	dir := filepath.Join(x.work, "-work-demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(x.root, "renamed-account", "-work-demo", "99999999-2222-3333-4444-555555555555.jsonl")
	if err := os.Symlink(gone, filepath.Join(dir, filepath.Base(gone))); err != nil {
		t.Fatal(err)
	}
	st := x.run()
	if st.Status != "partial" || st.DeadLinks != 0 {
		t.Fatalf("a link into a missing folder: want partial and 0 dead links, got %s and %d", st.Status, st.DeadLinks)
	}
}
