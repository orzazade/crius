package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// B6: list shows what a row blocks, in the text list and in the JSON the pane reads, and counts the repeats.
func TestListShowsWhatARowBlocksAndCountsRepeats(t *testing.T) {
	h := setup(t, "2026-10-30T09:00 NEED-OWNER cortex:lead -> crius — Sign in to the demo portal again. blocks: the nightly sync\n"+
		"2026-10-30T09:10 NEED-OWNER cortex:lead -> crius — May I restart the demo worker?\n"+
		"2026-10-30T09:20 ANSWER crius:lead -> cortex:lead — [queue q2] owner: yes\n"+
		"2026-10-30T09:40 NEED-OWNER cortex:lead -> crius — may I restart the demo worker\n")
	if got := cli(t, h, "list"); !strings.Contains(got, "Unblocks  the nightly sync") {
		t.Fatalf("want the blocks part shown as Unblocks, got:\n%s", got)
	}
	var v View
	if err := json.Unmarshal([]byte(cli(t, h, "list", "--json")), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Open) != 1 || v.Open[0].Unblocks != "the nightly sync" || v.Repeats != 1 {
		t.Fatalf("want one open row unblocking the nightly sync and 1 repeat, got %+v", v)
	}
}

// B6: cards --json gives the open rows not yet carded, shaped for AskUserQuestion; carded marks one, and a second
// carded is a no-op that says so.
func TestCardsListsOnlyUncardedOpenRowsAndCardedTwiceIsANoOp(t *testing.T) {
	h := setup(t, "2026-10-30T09:00 NEED-OWNER cortex:lead -> crius — Pick the store for the cache. unblocks: phase 2. options: Disk | Redis (my pick) | Memory | S3 | Tape\n"+
		"2026-10-30T09:10 NEED-OWNER cortex:lead -> crius — Sign in to the demo portal again\n"+
		"2026-10-30T09:20 NEED-OWNER cortex:lead -> crius — Old question\n"+
		"2026-10-30T09:30 ANSWER crius:lead -> cortex:lead — [queue q3] owner: done\n")
	var cards []Card
	if err := json.Unmarshal([]byte(cli(t, h, "cards", "--json")), &cards); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 || cards[0].ID != "q1" || cards[1].ID != "q2" {
		t.Fatalf("want cards q1 and q2 (q3 is answered), got %+v", cards)
	}
	c := cards[0]
	labels := []string{}
	for _, o := range c.Options {
		labels = append(labels, o.Label)
	}
	if c.Header != "cortex" || c.Unblocks != "phase 2." || !strings.Contains(c.Question, "Pick the store for the cache") ||
		strings.Join(labels, "|") != "Redis (my pick)|Disk|Memory|S3" {
		t.Fatalf("card q1 shape wrong: %+v", c)
	}
	if n := len(cards[1].Options); n < 2 || n > 4 {
		t.Fatalf("card q2 needs 2-4 options, got %+v", cards[1].Options)
	}
	if got := cli(t, h, "carded", "q1"); got != "q1 carded\n" {
		t.Fatalf("got %q", got)
	}
	if got := cli(t, h, "carded", "q1"); !strings.Contains(got, "q1 was carded already at 2026-10-30T14:00: nothing changed") {
		t.Fatalf("want a no-op message for the second carded, got %q", got)
	}
	cards = nil
	if err := json.Unmarshal([]byte(cli(t, h, "cards", "--json")), &cards); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].ID != "q2" {
		t.Fatalf("want only q2 left to card, got %+v", cards)
	}
	if b, err := os.ReadFile(filepath.Join(h, "state", "owner-queue.jsonl")); err != nil || !strings.Contains(string(b), `"carded":"2026-10-30T14:00"`) {
		t.Fatalf("carded not saved: %v %s", err, b)
	}
}

// Review 2 of B6, P1: an ask the owner answered more than a day ago opens again, and its card says the earlier answer.
// A GOAL lead that renews its block a day after the answer opens a row too.
func TestAnAskAnsweredOverADayAgoOpensWithTheEarlierAnswerOnItsCard(t *testing.T) {
	h := setup(t, "")
	status := filepath.Join(h, "falcon.md")
	goal := func(stamp, needs string) {
		t.Helper()
		if err := os.WriteFile(status, []byte("## GOAL ("+stamp+")\nGoal: g\n- [x] one · abc1234\nDone: 100% (1 of 1 milestones)\n"+
			"Next: none\nNeeds owner: "+needs+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h, "projects.toml"), []byte(fmt.Sprintf("[projects.falcon]\nleads = { lead = %q }\n", status)), 0o644); err != nil {
		t.Fatal(err)
	}
	goal("2026-10-30 09:00", "switch envhub on")
	cli(t, h, "list")
	cli(t, h, "answer", "q1", "done")
	goal("2026-10-30 14:30", "switch envhub on")
	cli(t, h, "list") // q2: a repeat, the answer is minutes old
	later := now.Add(26 * time.Hour)
	goal("2026-10-31 15:50", "switch envhub on")
	var b strings.Builder
	if err := run(h, later, []string{"cards", "--json"}, &b); err != nil {
		t.Fatal(err)
	}
	var cards []Card
	if err := json.Unmarshal([]byte(b.String()), &cards); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || !strings.Contains(cards[0].Question, "You answered on 2026-10-30T14:00: done") {
		t.Fatalf("want the renewed ask as a card with the earlier answer, got %+v", cards)
	}
}

// Review 3 of B6, P3: an untold repeat names its question in list, and reopen turns it into an open question.
func TestAnUntoldRepeatNamesItsQuestionAndReopenOpensIt(t *testing.T) {
	h := setup(t, "2026-10-30T09:00 NEED-OWNER cortex:lead -> crius — May I restart the demo worker?\n"+
		"2026-10-30T09:20 ANSWER crius:lead -> cortex:lead — [queue q1] owner: yes\n")
	cli(t, h, "list")
	for _, l := range []string{"cortex.log.remote", "crius.log.remote"} { // no log takes the answer back
		if err := os.WriteFile(filepath.Join(h, "bus", l), []byte("post with the box wrapper\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.OpenFile(filepath.Join(h, "bus", "cortex.log"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("2026-10-30T09:40 NEED-OWNER cortex:lead -> crius — May I restart the demo worker?\n")
	f.Close()
	if out := cli(t, h, "list"); !strings.Contains(out, "  ! q2 May I restart the demo worker? (repeat of q1, cortex): not told: ") {
		t.Fatalf("want the untold line to name the question, got:\n%s", out)
	}
	if got := cli(t, h, "reopen", "q2"); got != "q2 is open again\n" {
		t.Fatalf("got %q", got)
	}
	var v View
	if err := json.Unmarshal([]byte(cli(t, h, "list", "--json")), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Open) != 1 || v.Open[0].ID != "q2" || len(v.Untold) != 0 || v.Repeats != 0 {
		t.Fatalf("want q2 open, nothing untold, no repeats, got %+v", v)
	}
}
