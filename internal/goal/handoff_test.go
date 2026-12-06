package goal

import (
	"strings"
	"testing"
)

// B7: a lead keeps a handoff of about one page under a "## Handoff" heading; the restart ALERT says whether it exists.
func TestHandoffFindsTheSectionAndCountsItsLines(t *testing.T) {
	block := "## GOAL (2026-12-07 09:00)\nGoal: ship the demo\n- [ ] one\nDone: 0% (milestones)\nNext: one\nNeeds owner: nothing\n"
	for _, c := range []struct {
		name, text, want string
	}{
		{"none", block + "\n## Notes\nsome notes\n", "no ## Handoff section"},
		{"ok", block + "\n## Handoff\nwhere things are\n\nopen items\n\n## Notes\nlater\n", "handoff ok (3 lines)"},
		{"to the end", block + "## handoff (12-07)\nline\n\n\n", "handoff ok (1 line)"},
		{"fence inside", block + "## Handoff\nrun:\n```\n# a shell comment\n```\ndone\n## Notes\n", "handoff ok (5 lines)"},
		{"in a fence", block + "```\n## Handoff\nx\n```\n", "no ## Handoff section"},
		{"empty", block + "## Handoff\n\n## Notes\n", "handoff empty"},
		{"too long", block + "## Handoff\n" + strings.Repeat("line\n", 61), "handoff too long (61 lines, at most 60)"},
		{"just fits", block + "## Handoff\n" + strings.Repeat("line\n", 60), "handoff ok (60 lines)"},
	} {
		if got := Handoff(c.text); got != c.want {
			t.Errorf("%s: Handoff = %q, want %q", c.name, got, c.want)
		}
	}
}
