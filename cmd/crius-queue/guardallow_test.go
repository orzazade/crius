package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/guard"
)

// G1: the owner's "Allow once" on a guard card writes the one-time allow the refused command needs and tells the
// asking T3 thread; "Refuse" tells it no and writes none; an answer by someone else does nothing.
func TestGuardCardAnswerAllowsAndTellsTheThread(t *testing.T) {
	for _, c := range []struct {
		name, by, answer, told string
		allowed                bool
	}{
		{"owner allows", "owner", "Allow once", "The owner allowed `git branch -D old` once", true},
		{"owner refuses", "owner", "Refuse", "The owner refused `git branch -D old`", false},
		{"not the owner", "crius", "Allow once", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := setup(t, "")
			sent := filepath.Join(h, "t3-sent.txt")
			fake := filepath.Join(h, "fake-t3")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+sent+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("T3CODE_CLI_PATH", fake)
			st := guard.Store{Dir: filepath.Join(h, "state", "guard")}
			a, _, err := st.Ask(guard.Ask{Session: "sess-1", Thread: "mcp:t-1", Command: "git branch -D old", Host: guard.Host(), Rule: "git branch -D *"}, now)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(filepath.Join(h, "bus", "cortex.log"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("2026-10-30T09:00 NEED-OWNER crius:guard -> crius:lead — [guard " + a.ID + "] Allow once on " + a.Host +
				": `git branch -D old`? why: matches ask-first rule `git branch -D *`. options: Allow once | Refuse\n")
			f.Close()
			out := cli(t, h, "answer", "q1", "--by", c.by, c.answer)
			if strings.TrimSpace(out) != "[queue q1] "+c.answer {
				t.Fatalf("stdout must stay the one queue line, got %q", out)
			}
			ok, err := st.Consume("sess-1", "git branch -D old", now.Add(time.Minute))
			if err != nil || ok != c.allowed {
				t.Fatalf("Consume = %v, %v; want %v", ok, err, c.allowed)
			}
			got, _ := os.ReadFile(sent)
			if c.told == "" && len(got) > 0 || c.told != "" && !strings.Contains(string(got), "thread send mcp:t-1 [guard "+a.ID+"] "+c.told) {
				t.Fatalf("thread told %q, want %q", got, c.told)
			}
		})
	}
}

// An ordinary NEED-OWNER answered "Allow once" is not a guard card: nothing is written and nothing fails.
func TestAllowOnceOnAPlainCardWritesNothing(t *testing.T) {
	h := setup(t, "2026-10-30T09:00 NEED-OWNER cortex:lead -> crius — Restart the demo? options: Allow once | No\n")
	if out := cli(t, h, "answer", "q1", "Allow once"); strings.TrimSpace(out) != "[queue q1] Allow once" {
		t.Fatalf("got %q", out)
	}
	if _, err := os.Stat(filepath.Join(h, "state", "guard")); !os.IsNotExist(err) {
		t.Fatalf("a plain card touched the guard store: %v", err)
	}
}
