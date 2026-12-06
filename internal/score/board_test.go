package score

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// B8: a team-week is active with a line the team sent or a line in its own bus log; crius.log and waits.log hold
// other teams' lines and a sender with no project is no team (review P2). The board says why tokens are missing and
// what the counts leave out.
func TestReadBoardMarksActiveTeamWeeks(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "crius.log"), `2026-11-17T10:00 INFO acme:lead -> crius:lead — hello
2026-12-02T09:00 INFO owner -> crius:lead — a word
2026-12-02T09:30 this line is dated but not in the grammar
`)
	testutil.Write(t, filepath.Join(home, "bus", "waits.log"), "2026-12-02T10:00 INFO quiet:lead -> crius:lead — waiting\n")
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), `2026-11-24T10:00 INFO acme:lead -> crius:lead — started
2026-12-01T10:00 DONE acme:builder -> acme:lead — x
`)
	testutil.Write(t, filepath.Join(home, "bus", "bolt.log"), "2026-12-02T10:00 STATUS bolt:lead -> crius:lead — on it\n")
	b, err := ReadBoard(home)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"2026-W47 acme": true, "2026-W48 acme": true, "2026-W49 acme": true, "2026-W49 bolt": true,
		"2026-W49 quiet": true}
	if len(b.Active) != len(want) {
		t.Fatalf("active %v, want %v", b.Active, want)
	}
	for k := range want {
		if !b.Active[k] {
			t.Fatalf("active %v, want %v", b.Active, want)
		}
	}
	if !strings.HasPrefix(b.TokensNA, "n/a: no record.db at ") || b.Missing["escapes"] == "" || b.BigContext != nil ||
		strings.Join(b.Partial, ";") != "bus lines outside the bus grammar not read: 1" {
		t.Fatalf("board %+v", b)
	}
}

// B8: the transcript reader handles a line longer than its buffer whole (the reader copies only such lines), also as
// the last line with no newline.
func TestALongTranscriptLineIsReadWhole(t *testing.T) {
	_, home := testutil.Temp(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	pad := strings.Repeat("x", 3<<20)
	testutil.Write(t, filepath.Join(home, "state", "playbook", "run", "s1.jsonl"),
		`{"type":"user","message":{"content":"`+pad+`"}}`+"\n"+
			strings.TrimSuffix(transcript(at, "t1", "Bash", "bun ticket-check --ticket 93501", pad+" ticket-check 93501: 9 of 9 checks passed"), "\n"))
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r.Passes["93501"]; !has {
		t.Fatalf("a pass at the end of a 3 MB last line with no newline must count: %v", r.Passes)
	}
}
