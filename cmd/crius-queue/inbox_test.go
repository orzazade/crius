package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
