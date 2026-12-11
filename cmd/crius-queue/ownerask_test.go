package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/ownerask"
	"github.com/orzazade/crius/internal/ownerqueue"
)

func askOf(c Card) []ownerask.Question {
	q := ownerask.Question{Question: c.Question}
	for _, o := range c.Options {
		q.Options = append(q.Options, ownerask.Option{Label: o.Label, Description: o.Description})
	}
	return []ownerask.Question{q}
}

// crius-hook denies an AskUserQuestion that does not stand alone (docs/RULES.md §4), and a NEED-OWNER now names a .md
// question file that does: a card is built from that file, so Crius's relay passes the check (review of the owner-ask
// check, P1: every card was refused).
func TestACardIsBuiltFromTheQuestionFileItsLineNames(t *testing.T) {
	h := setup(t, "2026-12-12T02:25 NEED-OWNER cortex:lead -> crius — Tell the backend team about stuck orders? Full question: tickets/q/QUESTION.md. A send (pick), B don't, C edit first.\n")
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "ownerask", "testdata", "good-question.md"))
	if err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(h, "state", "tickets", "q", "QUESTION.md")
	if err := os.MkdirAll(filepath.Dir(q), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(q, b, 0o644); err != nil {
		t.Fatal(err)
	}
	var cards []Card
	if err := json.Unmarshal([]byte(cli(t, h, "cards", "--json")), &cards); err != nil || len(cards) != 1 {
		t.Fatalf("%v %+v", err, cards)
	}
	c := cards[0]
	if ps := ownerask.CheckAsk(askOf(c)); ps != nil {
		t.Fatalf("the card fails the ask check:\n%s\ncard: %+v", ownerask.Say(ps), c)
	}
	if len(c.Options) != 3 || !strings.HasPrefix(c.Options[0].Label, "A.") || !strings.HasSuffix(c.Options[0].Label, "(Recommended)") ||
		!strings.Contains(c.Question, "placing orders") || !strings.Contains(c.Question, q) {
		t.Fatalf("card: %+v", c)
	}
}

// A row with no options gets "Done" and "Not now", each said in a full sentence.
func TestTheDefaultOptionsSayWhatTheyDo(t *testing.T) {
	c := card(ownerqueue.Row{ID: "q1", From: "cortex:lead", Title: "Sign in again"}, nil)
	for _, o := range c.Options {
		if n := len(strings.Fields(o.Description)); n < 8 {
			t.Errorf("%q: %d words", o.Label, n)
		}
	}
}

// A question file on the asker's machine (the Legion's tickets folder is not pulled to the Mac) is named on the card,
// so Crius reads it there and writes the question; the old card alone would be denied (review round 2, P1).
func TestACardNamesAQuestionFileThatIsNotOnThisMachine(t *testing.T) {
	c := card(ownerqueue.Row{ID: "q1", From: "quotes:issues", Title: "Stuck orders?",
		Line: "2026-12-12T02:25 NEED-OWNER quotes:issues -> crius:lead — Stuck orders? Full question: tickets/x/Q.md. A send (pick)"},
		[]string{t.TempDir()})
	if c.QuestionFile != "tickets/x/Q.md" {
		t.Fatalf("card: %+v", c)
	}
}

// A file-backed card keeps the owner's earlier answer to the same question, as the old card does (review round 2, P3).
func TestAFileCardKeepsTheEarlierAnswer(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "ownerask", "testdata", "good-question.md"))
	if err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(t.TempDir(), "QUESTION.md")
	if err := os.WriteFile(q, b, 0o644); err != nil {
		t.Fatal(err)
	}
	c := card(ownerqueue.Row{ID: "q1", From: "quotes:issues", Line: "Stuck orders? " + q,
		Earlier: "you answered on 2026-12-10T09:00: send"}, nil)
	if !strings.Contains(c.Question, "You answered on 2026-12-10T09:00: send") || c.QuestionFile != "" {
		t.Fatalf("card: %+v", c)
	}
}
