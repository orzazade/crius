// Package goal reads the GOAL block at the top of a lead's status file (RULES 3.1). It imports nothing but the standard
// library, so the digest and wakewatch (which imports nothing from the ingest or the store) read one grammar.
package goal

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// State is a milestone's mark: [x] done, [~] in progress, [ ] not started.
type State byte

const (
	Todo  State = ' '
	Doing State = '~'
	Done  State = 'x'
)

// Milestone is one "- [x] <text> · <refs>" line.
type Milestone struct {
	State      State
	Text, Refs string
}

// Goal is a lead's GOAL block (RULES 3.1).
type Goal struct {
	Updated    time.Time
	Goal       string
	Milestones []Milestone
	Done       int
	DoneHow    string
	Next       string
	NeedsOwner string
}

// ErrLost is a status file with no GOAL block: the lead is lost (RULES 3.3).
var ErrLost = errors.New("no GOAL block (lead LOST)")

// Unreadable is a GOAL block outside the grammar: the line and why, never a guess at what was meant. Fix is the one-line
// fix from RULES 3.1 for that why, given where the why is found, so the two cannot drift apart; bus-post shows it when it
// refuses a lead's DONE (Crius nudged leads by hand three times on 12-05 with these fixes).
type Unreadable struct {
	Line     int
	Why, Fix string
}

func (u *Unreadable) Error() string {
	return fmt.Sprintf("GOAL block unreadable: line %d: %s", u.Line, u.Why)
}

var (
	headingRe   = regexp.MustCompile(`^## GOAL \((\d{4}-\d{2}-\d{2} \d{2}:\d{2})\)$`)
	goalHeadRe  = regexp.MustCompile(`^\s*#+\s*(GOAL\b|(?i:goal)\s*\()`) // a try at the heading; headingRe checks it
	fenceRe     = regexp.MustCompile("^(`{3,}|~{3,})")
	milestoneRe = regexp.MustCompile(`^- \[([x~ ])\] (.+)$`)
	doneRe      = regexp.MustCompile(`^Done: (\d{1,3})% \((.+)\)$`)
	countRe     = regexp.MustCompile(`\b\d+ of \d+\b`)
	// The rows claim of RULES 3.1: "rows: X of Y", then the end, " in <row file>" and/or "; <command>".
	rowsClaimRe = regexp.MustCompile(`(?i)^rows: (0|[1-9]\d*) of [1-9]\d*(?: in [^;]+)?(?:;.*)?$`)
)

// fieldHint is what each one-line field of RULES 3.1 holds, for the fix of a missing one.
var fieldHint = map[string]string{"Goal": "the end goal", "Next": "next milestone", "Needs owner": `what, or "nothing"`}

// ReadGoal reads the GOAL block of a status file. A file that cannot be read is an error of its own: it is never
// reported as LOST.
func ReadGoal(path string) (*Goal, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	g, err := ParseGoal(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return g, nil
}

// Rows gives the rows the Done line claims when it counts rows. The claim is read only in the RULES 3.1 form, as the
// one "N of M" of the text; anything else is not read, and the report says so. Five review rounds found prose that a
// looser reading took a milestone count from.
func (g *Goal) Rows() (int, bool) {
	m := rowsClaimRe.FindStringSubmatch(g.DoneHow)
	if m == nil || len(countRe.FindAllString(g.DoneHow, -1)) != 1 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil { // too large for an int: not the claim
		return 0, false
	}
	return n, true
}

// ParseGoal reads the first GOAL block of a status file outside code fences (``` or ~~~, closed by the same mark at
// least as long), in the exact form of RULES 3.1. A heading that is almost right (indented, one #, "GOAL" with no
// date, "Goal (" in another case) is an unreadable block, not LOST; a prose heading like "## Goal" is not a try. Blank lines in the
// block are skipped; the block ends at its "Needs owner:" line.
func ParseGoal(text string) (*Goal, error) {
	lines := strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n")
	at, fence := -1, "" // fence: the open code fence's marker
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if f := fenceRe.FindString(t); f != "" {
			switch {
			case fence == "":
				fence = f
			case f[0] == fence[0] && len(f) >= len(fence) && t == f:
				fence = ""
			}
			continue
		}
		if fence == "" && goalHeadRe.MatchString(l) {
			at = i
			break
		}
	}
	if at < 0 {
		return nil, ErrLost
	}
	bad := func(i int, why, fix string) error { return &Unreadable{i + 1, why, fix} }
	const headingFix = "write the heading as ## GOAL (YYYY-MM-DD HH:MM), the time of this update, with nothing after it"
	const oneLine = " (a wrapped line breaks the block; longer text goes below the block)"
	m := headingRe.FindStringSubmatch(strings.TrimRight(lines[at], " \t\r"))
	if m == nil {
		return nil, bad(at, "heading needs (YYYY-MM-DD HH:MM)", headingFix)
	}
	g := &Goal{}
	var err error
	if g.Updated, err = time.ParseInLocation("2006-01-02 15:04", m[1], time.Local); err != nil {
		return nil, bad(at, "heading needs (YYYY-MM-DD HH:MM)", headingFix)
	}
	// next returns the index and text of the next non-blank line (len(lines) at the end).
	next := func() (int, string) {
		for at++; at < len(lines); at++ {
			if l := strings.TrimRight(lines[at], " \t\r"); l != "" {
				return at, l
			}
		}
		return at, ""
	}
	field := func(name string) (string, error) {
		i, l := next()
		v, ok := strings.CutPrefix(l, name+": ")
		if !ok {
			return "", bad(i, "want "+name+":", "this line must be '"+name+": <"+fieldHint[name]+">' on one line; if it is the wrapped end of the line above, join it back"+oneLine)
		}
		return v, nil
	}
	if g.Goal, err = field("Goal"); err != nil {
		return nil, err
	}
	i, l := next()
	for {
		ms := milestoneRe.FindStringSubmatch(l)
		if ms == nil {
			break
		}
		text, refs := ms[2], ""
		if k := strings.LastIndex(text, " · "); k >= 0 {
			text, refs = text[:k], strings.TrimSpace(text[k+len(" · "):])
		}
		if State(ms[1][0]) == Done && refs == "" {
			return nil, bad(i, "a done milestone needs refs after ·", "end the [x] line with ' · <refs: sha, run id, bus line>' on that same line"+oneLine)
		}
		g.Milestones = append(g.Milestones, Milestone{State(ms[1][0]), text, refs})
		i, l = next()
	}
	switch {
	case strings.HasPrefix(l, "- ["):
		return nil, bad(i, "not in the grammar", "a milestone is '- [x] ', '- [~] ' or '- [ ] ' and its text on one line"+oneLine)
	case len(g.Milestones) == 0:
		return nil, bad(i, "want at least one milestone", "after the Goal: line come the milestones, one per line: '- [ ] <milestone>'; the goal is one line"+oneLine)
	case !strings.HasPrefix(l, "Done:"):
		return nil, bad(i, "not in the grammar", "after the milestones comes 'Done: N% (<how it was counted>)'; each milestone is one line"+oneLine)
	}
	d := doneRe.FindStringSubmatch(l)
	n := -1
	if d != nil {
		n, _ = strconv.Atoi(d[1])
	}
	if n < 0 || n > 100 {
		return nil, bad(i, "want Done: N% (how it was counted)", "write 'Done: N% (<how it was counted>)' with N from 0 to 100, on one line")
	}
	g.Done, g.DoneHow = n, d[2]
	if g.Next, err = field("Next"); err != nil {
		return nil, err
	}
	if g.NeedsOwner, err = field("Needs owner"); err != nil {
		return nil, err
	}
	return g, nil
}
