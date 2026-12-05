package goal

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const good = `# Status: falcon

Some notes before the block.

## GOAL (2026-10-17 02:40)
Goal: Falcon is Crius's senses.
- [x] Runs can see and think · 9c644de, bus 10-15T11:05
- [~] Sources flow again · mail · run 24628
- [ ] Mail stays live for 7 days

Done: 33% (1 of 3 milestones, equal weight)
Next: Sources flow again
Needs owner: nothing

## Open
- [ ] not a milestone of the block
`

// Step 5 P2: the GOAL block of RULES 3.1 is read field by field; prose before it and sections after it are not.
func TestParseGoalReadsTheBlock(t *testing.T) {
	g, err := ParseGoal(good)
	if err != nil {
		t.Fatal(err)
	}
	want := &Goal{
		Updated: time.Date(2026, 10, 17, 2, 40, 0, 0, time.Local),
		Goal:    "Falcon is Crius's senses.",
		Milestones: []Milestone{
			{State: Done, Text: "Runs can see and think", Refs: "9c644de, bus 10-15T11:05"},
			{State: Doing, Text: "Sources flow again · mail", Refs: "run 24628"},
			{State: Todo, Text: "Mail stays live for 7 days"},
		},
		Done: 33, DoneHow: "1 of 3 milestones, equal weight", Next: "Sources flow again", NeedsOwner: "nothing",
	}
	if !reflect.DeepEqual(g, want) {
		t.Fatalf("%+v", g)
	}
}

// No block is LOST (RULES 3.3); a block outside the grammar is unreadable with the line and why, never a guess.
func TestParseGoalTellsLostFromUnreadable(t *testing.T) {
	if _, err := ParseGoal("# Status\n\n**Goal:** prose, no block\n"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	for _, c := range []struct{ old, new, why string }{
		{"## GOAL (2026-10-17 02:40)", "## GOAL (updated 2026-10-16)", "line 5: heading needs (YYYY-MM-DD HH:MM)"},
		{"## GOAL (2026-10-17 02:40)", "## GOAL (updated 2026-10-17 02:40)", "line 5: heading needs (YYYY-MM-DD HH:MM)"},
		{"Goal: Falcon is Crius's senses.\n", "", "line 6: want Goal:"},
		{"Goal: Falcon is Crius's senses.", "Goal: \t", "line 6: want Goal:"},
		{"- [ ] Mail stays live for 7 days", "  wrapped milestone text", "line 9: not in the grammar"},
		{"- [x] Runs can see and think · 9c644de, bus 10-15T11:05", "- [x] Runs can see and think", "line 7: a done milestone needs refs after ·"},
		{"- [x] Runs", "- [v] Runs", "line 7: not in the grammar"},
		{"Done: 33% (1 of 3 milestones, equal weight)", "Done: 33%", "line 11: want Done: N% (how it was counted)"},
		{"Done: 33% (", "Done: 133% (", "line 11: want Done: N% (how it was counted)"},
		{"Next: Sources flow again\n", "", "line 12: want Next:"},
		{"Needs owner: nothing\n", "", "line 14: want Needs owner:"},
		{"- [x] Runs can see and think · 9c644de, bus 10-15T11:05\n- [~] Sources flow again · mail · run 24628\n- [ ] Mail stays live for 7 days\n", "", "line 8: want at least one milestone"},
	} {
		if !strings.Contains(good, c.old) {
			t.Fatal("bad case", c.old)
		}
		_, err := ParseGoal(strings.Replace(good, c.old, c.new, 1))
		var u *Unreadable
		if !errors.As(err, &u) || u.Error() != "GOAL block unreadable: "+c.why {
			t.Errorf("%q: %v", c.new, err)
		}
	}
}

// Review of 909b68e: an example block in a code fence is not the lead's block, and a heading that is almost right
// (indented, other case, one #) is an unreadable block, not LOST.
func TestParseGoalSkipsFencesAndCatchesNearMisses(t *testing.T) {
	fenced := "# Status\n\n```\n## GOAL (2020-01-01 00:00)\nGoal: old example\n- [x] a · abc1234\nDone: 100% (example)\nNext: x\nNeeds owner: nothing\n```\n\n" +
		strings.TrimPrefix(good, "# Status: falcon\n")
	if g, err := ParseGoal(fenced); err != nil || g.Goal != "Falcon is Crius's senses." {
		t.Fatal(g, err)
	}
	if g, err := ParseGoal("\ufeff" + good[strings.Index(good, "## GOAL"):]); err != nil || g.Done != 33 {
		t.Fatal("a BOM before a good block:", err)
	}
	if _, err := ParseGoal("```\n## GOAL (2020-01-01 00:00)\n```\nno block outside the fence\n"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	// Review of a4908e3: a prose "## Goal" heading is not a try at the block; ~~~ fences and longer fences count.
	block := good[strings.Index(good, "## GOAL"):]
	for _, before := range []string{"# S\n## Goal\nship it\n\n", "## Goal and scope\nx\n", "~~~\n## GOAL (2020-01-01 00:00)\nGoal: EXAMPLE\n~~~\n",
		"````\n```\n## GOAL (2020-01-01 00:00)\nGoal: EXAMPLE\n````\n", "```\n~~~\n## GOAL (2020-01-01 00:00)\nGoal: EXAMPLE\n```\n"} {
		if g, err := ParseGoal(before + block); err != nil || g.Goal != "Falcon is Crius's senses." {
			t.Errorf("%q: %v %v", before, g, err)
		}
	}
	for _, h := range []string{"   ## GOAL (2026-10-17 02:40)", "## Goal (2026-10-17 02:40)", "# GOAL — crius:build"} {
		var u *Unreadable
		if _, err := ParseGoal(h + "\nGoal: x\n"); !errors.As(err, &u) || u.Line != 1 || u.Why != "heading needs (YYYY-MM-DD HH:MM)" {
			t.Errorf("%q: %v", h, err)
		}
	}
}

// A file that cannot be read is a failure to look, not LOST (shared rules: "found nothing" and "failed to look"
// are different states).
func TestReadGoalFailsLoudOnAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadGoal(filepath.Join(dir, "missing.md")); err == nil || errors.Is(err, ErrLost) || !strings.Contains(err.Error(), "missing.md") {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "STATUS.md")
	if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if g, err := ReadGoal(p); err != nil || g.Done != 33 {
		t.Fatal(g, err)
	}
}

// Every unreadable block carries the one-line fix bus-post shows when it refuses the lead's DONE.
func TestEveryUnreadableBlockHasAFix(t *testing.T) {
	ok := "## GOAL (2026-12-05 23:58)\nGoal: g\n- [x] m · abc1234\nDone: 100% (1 of 1)\nNext: n\nNeeds owner: nothing\n"
	for _, c := range []struct{ from, to, why string }{
		{"## GOAL (2026-12-05 23:58)", "## GOAL (2026-12-05)", "heading needs"},
		{"## GOAL (2026-12-05 23:58)", "## GOAL (2026-13-05 23:58)", "heading needs"},
		{"Goal: g", "goal: g", "want Goal:"},
		{" · abc1234", "", "needs refs"},
		{"- [x] m · abc1234", "- [X] m", "not in the grammar"},
		{"- [x] m · abc1234", "", "at least one milestone"},
		{"Done: 100%", "  wrapped\nDone: 100%", "not in the grammar"},
		{"Done: 100% (1 of 1)", "Done: 101% (1 of 1)", "want Done:"},
		{"Next: n", "next: n", "want Next:"},
		{"Needs owner: nothing", "Needs owner:", "want Needs owner:"},
	} {
		_, err := ParseGoal(strings.Replace(ok, c.from, c.to, 1))
		var u *Unreadable
		if !errors.As(err, &u) || !strings.Contains(u.Why, c.why) || u.Fix == "" {
			t.Errorf("%q -> %q: want unreadable %q with a fix, got %v (fix %q)", c.from, c.to, c.why, err, fixOf(u))
		}
	}
	if _, err := ParseGoal(ok); err != nil {
		t.Fatal(err)
	}
}

func fixOf(u *Unreadable) string {
	if u == nil {
		return ""
	}
	return u.Fix
}
