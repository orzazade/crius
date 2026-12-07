package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// doneItem files a DONE from demo:builder for evidence item "B4" on shaA, with the given gate.
func doneItem(t *testing.T, db *sql.DB, gate string) string {
	t.Helper()
	id, err := FileDone(context.Background(), db, DoneInput{Source: "bus:x:1", Project: "demo", Builder: "demo:builder",
		Item: "B4 export button", Sha: "abc1234", Gate: gate, Criteria: "go test ./... passes on abc1234 (41 passed)",
		TS: "2026-12-01T10:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func verdict(t *testing.T, db *sql.DB, item, checker string, pass bool, n int) error {
	t.Helper()
	_, err := FileVerdict(context.Background(), db, VerdictInput{Item: item, Checker: checker, Pass: pass,
		Ref: fmt.Sprint("event:", n), TS: fmt.Sprintf("2026-12-01T11:%02d:00Z", n)})
	return err
}

func TestADoneFilesOneItemWithItsBuilderShaAndGate(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "merge")
	if again := doneItem(t, db, "merge"); again != id {
		t.Fatalf("the same DONE filed again gave %s, want %s", again, id)
	}
	var n int
	var project, builder, sha, gate, key, state string
	if err := db.QueryRow("select count(*), max(project), max(builder), max(sha), max(gate), max(evidence_item),"+
		" max(state) from item").Scan(&n, &project, &builder, &sha, &gate, &key, &state); err != nil {
		t.Fatal(err)
	}
	if n != 1 || id != "demo#1" || project != "demo" || builder != "demo:builder" || sha != "abc1234" || gate != "merge" ||
		key != "B4" || state != "open" {
		t.Fatalf("got %d rows: %s %s %s %s %s %s %s", n, id, project, builder, sha, gate, key, state)
	}
}

func TestTheBuildersOwnVerdictIsRefusedAndTheItemStaysOpen(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "small")
	err := verdict(t, db, id, "demo:builder", true, 1)
	if !IsRefused(err) || !strings.Contains(err.Error(), "built "+id) {
		t.Fatalf("want refused naming the builder, got %v", err)
	}
	if acceptRows(t, db) != 0 || itemState(t, db, id) != "open" {
		t.Fatalf("acceptance rows %d, state %s", acceptRows(t, db), itemState(t, db, id))
	}
}

func TestAVerdictFromNoIndependentRoleIsRefused(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "small")
	err := verdict(t, db, id, "demo:dev", true, 1)
	if !IsRefused(err) || !strings.Contains(err.Error(), "not an independent checker") {
		t.Fatalf("want refused, got %v", err)
	}
}

func TestASmallItemIsAcceptedByOneIndependentPass(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "small")
	if err := verdict(t, db, id, "demo:qa", true, 1); err != nil {
		t.Fatal(err)
	}
	if err := verdict(t, db, id, "demo:qa", true, 1); err != nil { // the same line again: no second row
		t.Fatal(err)
	}
	var reviewer, rev string
	if err := db.QueryRow("select reviewer, revision from acceptance where item = ?", id).Scan(&reviewer, &rev); err != nil {
		t.Fatal(err)
	}
	if acceptRows(t, db) != 1 || reviewer != "demo:qa" || rev != "abc1234" || itemState(t, db, id) != "accepted" {
		t.Fatalf("rows %d reviewer %s rev %s state %s", acceptRows(t, db), reviewer, rev, itemState(t, db, id))
	}
}

func TestAMergeItemNeedsThreeCheckersAndMorePassesThanFails(t *testing.T) {
	for _, c := range []struct {
		name  string
		votes []bool // crius:lead, demo:qa, demo:qa2
		want  string
	}{
		{"two passes", []bool{true, true}, "open"},
		{"2 pass 1 fail", []bool{true, false, true}, "accepted"},
		{"1 pass 2 fail", []bool{false, true, false}, "open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, db := openStore(t)
			id := doneItem(t, db, "merge")
			for i, pass := range c.votes {
				if err := verdict(t, db, id, []string{"crius:lead", "demo:qa", "demo:qa-2"}[i], pass, i+1); err != nil {
					t.Fatal(err)
				}
			}
			if got := itemState(t, db, id); got != c.want {
				t.Fatalf("state %s, want %s", got, c.want)
			}
			if want := map[string]int{"open": 0, "accepted": 1}[c.want]; acceptRows(t, db) != want {
				t.Fatalf("acceptance rows %d, want %d", acceptRows(t, db), want)
			}
		})
	}
}

func TestACheckersNewestVerdictCounts(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "merge")
	for i, v := range []struct {
		who  string
		pass bool
	}{{"demo:qa", false}, {"demo:qa-2", true}, {"crius:lead", false}, {"demo:qa", true}} {
		if err := verdict(t, db, id, v.who, v.pass, i+1); err != nil {
			t.Fatal(err)
		}
	}
	tl, err := ItemTally(context.Background(), db, id)
	if err != nil {
		t.Fatal(err)
	}
	if tl.Checkers != 3 || tl.Passes != 2 || tl.Fails != 1 || !tl.Met || itemState(t, db, id) != "accepted" {
		t.Fatalf("tally %+v, state %s", tl, itemState(t, db, id))
	}
}

// handItem files item B4 on abc1234 (built by builder, the given gate) next to acceptFixture's demo#1, and gives its id
// and the fixture's CI and review events.
func handItem(t *testing.T, builder, gate string) (db *sql.DB, id, ci, review string) {
	t.Helper()
	db, ev := acceptFixture(t)
	id, err := FileDone(context.Background(), db, DoneInput{Source: "bus:y:1", Project: "demo", Builder: builder,
		Item: "B4", Sha: "abc1234", Gate: gate, Criteria: "x", TS: "2026-10-19T10:30:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	return db, id, ev["ciA"], ev["revA"]
}

// The hand path: crius-rec record accept with the builder's own VERIFIED as the review is refused.
func TestRecordAcceptWithTheBuildersOwnReviewIsRefused(t *testing.T) {
	db, id, ci, review := handItem(t, "crius:lead", "small") // revA is crius:lead's VERIFIED
	_, err := RecordAccept(db, AcceptInput{Item: id, Revision: "abc1234", Checks: []string{"1=" + ci}, Review: review,
		By: "crius"})
	if !IsRefused(err) || !strings.Contains(err.Error(), "built "+id) {
		t.Fatalf("want refused, got %v", err)
	}
	if acceptRows(t, db) != 0 || itemState(t, db, id) != "open" {
		t.Fatal("an acceptance was written")
	}
	// another builder's item takes the same review
	db, id, ci, review = handItem(t, "demo:builder", "small")
	if _, err := RecordAccept(db, AcceptInput{Item: id, Revision: "abc1234", Checks: []string{"1=" + ci}, Review: review,
		By: "crius"}); err != nil {
		t.Fatal(err)
	}
}

// The hand path cannot close a merge item before three checkers.
func TestRecordAcceptOfAMergeItemWithoutThreeCheckersIsRefused(t *testing.T) {
	db, id, ci, review := handItem(t, "demo:builder", "merge")
	_, err := RecordAccept(db, AcceptInput{Item: id, Revision: "abc1234", Checks: []string{"1=" + ci}, Review: review,
		By: "crius"})
	if !IsRefused(err) || !strings.Contains(err.Error(), "0 of 3 checkers") {
		t.Fatalf("want refused, got %v", err)
	}
}

// The item word has an id's shape: an upper-case letter first and a digit (review of 9666e5c1, decision 3).
func TestTheItemWordIsTheFirstWordWithAnIDShape(t *testing.T) {
	for in, want := range map[string]string{"B4 export button": "B4", "crius-next B1+B3 (score, gate)": "B1+B3",
		"(F-118) done": "F-118", "AB-7 fix": "AB-7", "demo#4": "", "export button": "", "v2 build": "",
		"env020 deploy": "", "k8s probe": "", "2fa login": ""} {
		if got := ItemWord(in); got != want {
			t.Errorf("ItemWord(%q) = %q, want %q", in, got, want)
		}
	}
}

// One rule for crius-score, ingest and digest/verify.go: crius:lead, or a role that is qa, qa<digits> or starts qa-.
func TestIndependentIsCriusLeadOrAQARole(t *testing.T) {
	for sender, want := range map[string]bool{"crius:lead": true, "demo:qa": true, "demo:qa-2": true, "qa": true,
		"demo:qa2": true, "demo:qa12": true, "demo:qa2x": false, "demo:qaboss": false, "demo:lead": false,
		"demo:aqa": false, "demo:squad": false, "crius:digest": false} {
		if got := Independent(sender); got != want {
			t.Errorf("Independent(%q) = %v, want %v", sender, got, want)
		}
	}
}

// A DONE for an item that is no longer open opens a new item (decision 4).
func TestADoneForAnAcceptedItemOpensANewItem(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "small")
	if err := verdict(t, db, id, "demo:qa", true, 1); err != nil {
		t.Fatal(err)
	}
	again, err := FileDone(context.Background(), db, DoneInput{Source: "bus:x:2", Project: "demo", Builder: "demo:builder",
		Item: "B4 export button", Sha: "def5678", Gate: "small", Criteria: "x", TS: "2026-12-01T12:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	if again == id || itemState(t, db, id) != "accepted" || itemState(t, db, again) != "open" {
		t.Fatalf("second DONE filed %s (first %s, %s)", again, id, itemState(t, db, id))
	}
}

// Only verdicts at or after an item's newest DONE count: a re-DONE at a new sha starts the count again (decision 4).
func TestAReDoneStartsTheCountAgain(t *testing.T) {
	_, _, db := openStore(t)
	id := doneItem(t, db, "small")
	if err := verdict(t, db, id, "demo:qa", false, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := FileDone(context.Background(), db, DoneInput{Source: "bus:x:2", Project: "demo", Builder: "demo:builder",
		Item: "B4 export button", Sha: "def5678", Gate: "small", Criteria: "x", TS: "2026-12-01T11:05:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := verdict(t, db, id, "demo:qa-2", true, 10); err != nil {
		t.Fatal(err)
	}
	if got := itemState(t, db, id); got != "accepted" {
		tl, _ := ItemTally(context.Background(), db, id)
		t.Fatalf("state %s, tally %+v: the fail on the old sha still counts", got, tl)
	}
}
