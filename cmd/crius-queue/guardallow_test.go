package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/guard"
)

// G1: the owner's "Allow once" on a guard card writes the one-time allow the refused command needs; "Refuse" or an
// answer by someone else writes none.
func TestGuardCardAllowOnceWritesTheAllow(t *testing.T) {
	for _, c := range []struct {
		name, by, answer string
		allowed          bool
	}{
		{"owner allows", "owner", "Allow once", true},
		{"owner refuses", "owner", "Refuse", false},
		{"not the owner", "crius", "Allow once", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := guard.ID("sess-1", "git branch -D old")
			h := setup(t, "2026-10-30T09:00 NEED-OWNER crius:guard -> crius:lead — [guard "+id+"] Allow once on "+guard.Host()+
				": `git branch -D old`? why: matches ask-first rule `git branch -D *`. options: Allow once | Refuse\n")
			st := guard.Store{Dir: filepath.Join(h, "state", "guard")}
			if _, _, err := st.Ask(guard.Ask{Session: "sess-1", Command: "git branch -D old", Host: guard.Host(), Rule: "git branch -D *"}, now); err != nil {
				t.Fatal(err)
			}
			out := cli(t, h, "answer", "q1", "--by", c.by, c.answer)
			if got := strings.Contains(out, "allowed once"); got != c.allowed {
				t.Fatalf("output says allowed=%v, want %v:\n%s", got, c.allowed, out)
			}
			ok, err := st.Consume("sess-1", "git branch -D old", now.Add(time.Minute))
			if err != nil || ok != c.allowed {
				t.Fatalf("Consume = %v, %v; want %v", ok, err, c.allowed)
			}
		})
	}
}

// An ordinary NEED-OWNER answered "Allow once" is not a guard card: nothing is written and nothing fails.
func TestAllowOnceOnAPlainCardWritesNothing(t *testing.T) {
	h := setup(t, "2026-10-30T09:00 NEED-OWNER cortex:lead -> crius — Restart the demo? options: Allow once | No\n")
	if out := cli(t, h, "answer", "q1", "Allow once"); strings.Contains(out, "allowed once") {
		t.Fatalf("a plain card wrote an allow:\n%s", out)
	}
}
