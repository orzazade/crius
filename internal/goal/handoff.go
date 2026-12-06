package goal

import (
	"fmt"
	"regexp"
	"strings"
)

// HandoffMax is the most lines a lead's handoff may hold: about one page (B7, small fresh sessions).
const HandoffMax = 60

var (
	handoffRe = regexp.MustCompile(`(?i)^## handoff\b`)
	sectionRe = regexp.MustCompile(`^#{1,2} `)
)

// Handoff says, in one phrase for the restart ALERT, whether a status file has its handoff: a "## Handoff" heading
// outside code fences whose section (to the next "#" or "##" heading, or the end) holds 1 to HandoffMax lines, trailing
// blank lines not counted.
func Handoff(text string) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n"), "\n")
	fence := ""
	// inFence moves the fence state over line l and says whether l is a fence line or inside a fence.
	inFence := func(l string) bool {
		t := strings.TrimSpace(l)
		if f := fenceRe.FindString(t); f != "" {
			if fence == "" {
				fence = f
			} else if f[0] == fence[0] && len(f) >= len(fence) && strings.Trim(t, f[:1]) == "" {
				fence = ""
			}
			return true
		}
		return fence != ""
	}
	for i, l := range lines {
		if inFence(l) || !handoffRe.MatchString(l) {
			continue
		}
		n, last := 0, 0
		for _, s := range lines[i+1:] {
			if !inFence(s) && sectionRe.MatchString(s) {
				break
			}
			n++
			if strings.TrimSpace(s) != "" {
				last = n
			}
		}
		switch {
		case last == 0:
			return "handoff empty"
		case last > HandoffMax:
			return fmt.Sprintf("handoff too long (%d lines, at most %d)", last, HandoffMax)
		}
		if last == 1 {
			return "handoff ok (1 line)"
		}
		return fmt.Sprintf("handoff ok (%d lines)", last)
	}
	return "no ## Handoff section"
}
