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
				if err := verdict(t, db, id, []string{"crius:lead", "demo:qa", "demo:qa2"}[i], pass, i+1); err != nil {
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
	}{{"demo:qa", false}, {"demo:qa2", true}, {"crius:lead", false}, {"demo:qa", true}} {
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

// The hand path: crius-rec record accept with the builder's own VERIFIED as the review is refused.
func TestRecordAcceptWithTheBuildersOwnReviewIsRefused(t *testing.T) {
	db, _ := acceptFixture(t)
	if _, err := FileDone(context.Background(), db, DoneInput{Source: "bus:y:1", Project: "demo", Builder: "crius:lead",
		Item: "demo#1", Sha: "abc1234", Gate: "small", Criteria: "x", TS: "2026-10-19T10:30:00Z"}); err != nil {
		t.Fatal(err)
	}
	ev := map[string]string{}
	for _, name := range []string{"revA", "ciA"} {
		var n int
		db.QueryRow("select id from event where source_key = ?", "t:"+name).Scan(&n)
		ev[name] = fmt.Sprint("event:", n)
	}
	_, err := RecordAccept(db, AcceptInput{Item: "demo#1", Revision: "abc1234",
		Checks: []string{"1=" + ev["ciA"], "2=" + ev["ciA"]}, Review: ev["revA"], By: "crius"})
	if !IsRefused(err) || !strings.Contains(err.Error(), "built demo#1") {
		t.Fatalf("want refused, got %v", err)
	}
	if acceptRows(t, db) != 0 || itemState(t, db, "demo#1") != "open" {
		t.Fatal("an acceptance was written")
	}
}

// The hand path cannot close a merge item before three checkers.
func TestRecordAcceptOfAMergeItemWithoutThreeCheckersIsRefused(t *testing.T) {
	db, _ := acceptFixture(t)
	if _, err := FileDone(context.Background(), db, DoneInput{Source: "bus:y:1", Project: "demo", Builder: "demo:builder",
		Item: "demo#1", Sha: "abc1234", Gate: "merge", Criteria: "x", TS: "2026-10-19T10:30:00Z"}); err != nil {
		t.Fatal(err)
	}
	var a, r int
	db.QueryRow("select id from event where source_key = 't:ciA'").Scan(&a)
	db.QueryRow("select id from event where source_key = 't:revA'").Scan(&r)
	_, err := RecordAccept(db, AcceptInput{Item: "demo#1", Revision: "abc1234",
		Checks: []string{fmt.Sprint("1=event:", a), fmt.Sprint("2=event:", a)}, Review: fmt.Sprint("event:", r), By: "crius"})
	if !IsRefused(err) || !strings.Contains(err.Error(), "0 of 3 checkers") {
		t.Fatalf("want refused, got %v", err)
	}
}

// The project's own name is no item word: it would match every line that mentions the project.
func TestTheItemWordIsTheFirstWordWithALetterAndADigit(t *testing.T) {
	for in, want := range map[string]string{"B4 export button": "B4", "crius-next B1+B3 (score, gate)": "B1+B3",
		"(F-118) done": "F-118", "demo#4": "demo#4", "export button": ""} {
		if got := ItemWord(in); got != want {
			t.Errorf("ItemWord(%q) = %q, want %q", in, got, want)
		}
	}
}
