package ingest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// busItem writes an evidence file for item B4 on abc1234 (kind given, none when "") and a DONE from demo:builder
// that names it, then the given lines, on the demo bus.
func (x *ic) busItem(kind string, after ...string) {
	x.t.Helper()
	ev := filepath.Join(x.root, "ev-b4.txt")
	body := "item: B4 export button\nsha: abc1234\ntest: go test ./...\ncounts: 41 passed, 0 failed\nexit: 0\n" +
		"where: branch demo/b4\nreadback: git log -1 demo/b4\n"
	if kind != "" {
		body += "kind: " + kind + "\n"
	}
	testutil.Write(x.t, ev, body)
	done := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local) // the evidence was written with the DONE
	if err := os.Chtimes(ev, done, done); err != nil {
		x.t.Fatal(err)
	}
	text := "2026-12-08T10:00 DONE demo:builder -> crius:lead — B4 export button sha=abc1234 · evidence: " + ev + "\n"
	for _, l := range after {
		text += l + "\n"
	}
	appendFile(x.t, filepath.Join(x.home, "bus", "demo.log"), text)
}

func (x *ic) itemRow() []string {
	x.t.Helper()
	r := x.q("select id, project, sha, builder, gate, evidence_item, state from item")
	if len(r) != 1 {
		x.t.Fatalf("item rows: %v", r)
	}
	return r[0]
}

func TestADoneWithEvidenceOpensAnItem(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("")
	x.run()
	if got := fmt.Sprint(x.itemRow()); got != "[demo#1 demo abc1234 demo:builder small B4 open]" {
		t.Fatalf("item %s", got)
	}
}

func TestAnIndependentVerifiedAcceptsASmallItem(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("small", "2026-12-08T10:30 VERIFIED demo:qa -> demo:lead — B4 · clean checkout abc1234, 41 passed")
	x.run()
	if got := x.itemRow()[6]; got != "accepted" {
		t.Fatalf("state %s", got)
	}
	if got := fmt.Sprint(x.q("select item, reviewer, revision from acceptance")); got != "[[demo#1 demo:qa abc1234]]" {
		t.Fatalf("acceptance %s", got)
	}
}

func TestACriusLeadVerifiedToTheProjectNamingTheShaCounts(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("", "2026-12-08T10:30 VERIFIED crius:lead -> demo:lead — abc1234 · re-ran go test, 41 passed")
	x.run()
	if got := fmt.Sprint(x.q("select item, reviewer from acceptance")); got != "[[demo#1 crius:lead]]" {
		t.Fatalf("acceptance %s", got)
	}
}

func TestTheBuildersOwnVerifiedAcceptsNothing(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("", "2026-12-08T10:30 VERIFIED demo:builder -> demo:lead — B4 · my own re-run, 41 passed",
		"2026-12-08T10:31 VERIFIED demo:dev -> demo:lead — B4 · a peer check")
	x.run()
	if got := x.itemRow()[6]; got != "open" {
		t.Fatalf("state %s", got)
	}
	if n := x.one("select count(*) from acceptance") + x.one("select count(*) from verdict"); n != "00" {
		t.Fatalf("acceptance and verdict rows %s, want none", n)
	}
}

func TestAVerdictBeforeTheDoneIsNoCheckOfIt(t *testing.T) {
	x := newIC(t, cfg{})
	appendFile(t, filepath.Join(x.home, "bus", "demo.log"),
		"2026-12-08T09:00 VERIFIED demo:qa -> demo:lead — B4 · an older B4\n")
	x.busItem("")
	x.run()
	if got := x.itemRow()[6]; got != "open" {
		t.Fatalf("state %s", got)
	}
}

func TestAMergeItemIsAcceptedOnlyByAMajorityOfThreeCheckers(t *testing.T) {
	pass := func(who string, min int) string {
		return fmt.Sprintf("2026-12-08T10:%02d VERIFIED %s -> demo:lead — B4 · 41 passed", min, who)
	}
	fail := func(who string, min int) string {
		return fmt.Sprintf("2026-12-08T10:%02d FAIL %s -> demo:lead — B4 FAIL on abc1234: export empty", min, who)
	}
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"two passes", []string{pass("demo:qa", 10), pass("crius:lead", 11)}, "open"},
		{"2 pass 1 fail", []string{pass("demo:qa", 10), fail("demo:qa-2", 11), pass("crius:lead", 12)}, "accepted"},
		{"1 pass 2 fail", []string{fail("demo:qa", 10), pass("demo:qa-2", 11), fail("crius:lead", 12)}, "open"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newIC(t, cfg{})
			x.busItem("merge", c.lines...)
			x.run()
			if got := x.itemRow()[6]; got != c.want {
				t.Fatalf("state %s, want %s; verdicts %v", got, c.want, x.q("select checker, pass from verdict"))
			}
		})
	}
}

func TestReIngestAddsNoRows(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("merge", "2026-12-08T10:10 VERIFIED demo:qa -> demo:lead — B4 · 41 passed",
		"2026-12-08T10:11 FAIL demo:qa-2 -> demo:lead — B4 FAIL: export empty",
		"2026-12-08T10:12 VERIFIED crius:lead -> demo:lead — abc1234 · 41 passed")
	x.run()
	count := func() string {
		return fmt.Sprint(x.one("select count(*) from item"), x.one("select count(*) from verdict"),
			x.one("select count(*) from acceptance"))
	}
	first := count()
	if first != "131" {
		t.Fatalf("item, verdict, acceptance rows %s, want 1 3 1", first)
	}
	x.run()
	// a re-read of the whole log (as after a lineVersion change) files nothing twice
	x.q("update coverage set sha = 'old' where source = 'bus'")
	x.run()
	if got := count(); got != first {
		t.Fatalf("after re-ingest %s, want %s", got, first)
	}
}

func TestAReReadDoneWhoseEvidenceIsGoneKeepsItsItemAndWarnsNothing(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("")
	x.run()
	if err := os.Remove(filepath.Join(x.root, "ev-b4.txt")); err != nil {
		t.Fatal(err)
	}
	x.q("update coverage set sha = 'old' where source = 'bus'")
	st := x.run()
	if st.DoneNoItem != 0 || x.one("select count(*) from item") != "1" {
		t.Fatalf("DoneNoItem %d, warnings %v", st.DoneNoItem, st.Warnings)
	}
}

// No back-fill: a DONE before the start date opens no item (decision 1).
func TestADoneBeforeTheItemsStartOpensNoItem(t *testing.T) {
	x := newIC(t, cfg{})
	ev := filepath.Join(x.root, "ev.txt")
	testutil.Write(t, ev, "item: B4 x\nsha: abc1234\ntest: t\ncounts: 1\nexit: 0\nwhere: w\nreadback: r\n")
	appendFile(t, filepath.Join(x.home, "bus", "demo.log"),
		"2026-12-06T23:50 DONE demo:builder -> crius:lead — B4 · evidence: "+ev+"\n")
	x.run()
	if n := x.one("select count(*) from item"); n != "0" {
		t.Fatalf("items %s, want none before the start date", n)
	}
}

// Evidence written more than 10 minutes after its DONE is a rewrite: no item, and one warning for the run (decision 2).
func TestEvidenceRewrittenAfterTheDoneOpensNoItem(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("")
	later := time.Date(2026, 12, 8, 10, 11, 0, 0, time.Local)
	if err := os.Chtimes(filepath.Join(x.root, "ev-b4.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	st := x.run()
	if n := x.one("select count(*) from item"); n != "0" {
		t.Fatalf("items %s, want none from rewritten evidence", n)
	}
	var w []string
	for _, s := range st.Warnings {
		if strings.Contains(s, "written more than 10 min after") {
			w = append(w, s)
		}
	}
	if len(w) != 1 || !strings.Contains(w[0], "1 DONE") {
		t.Fatalf("want one warning naming 1 DONE, got %v", st.Warnings)
	}
}

// M3.1 and M3/x are other ids, not M3; "M3." at a sentence end is M3 (decision 3).
func TestAVerdictNamesTheItemWordWhole(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("", "2026-12-08T10:30 VERIFIED demo:qa -> demo:lead — B4.1 · 41 passed",
		"2026-12-08T10:31 VERIFIED demo:qa -> demo:lead — B4/export · 41 passed")
	x.run()
	if got := x.itemRow()[6]; got != "open" {
		t.Fatalf("state %s: B4.1 or B4/export was read as B4", got)
	}
	appendFile(t, filepath.Join(x.home, "bus", "demo.log"), "2026-12-08T10:32 VERIFIED demo:qa -> demo:lead — checked B4.\n")
	x.run()
	if got := x.itemRow()[6]; got != "accepted" {
		t.Fatalf("state %s: 'B4.' at a sentence end names B4", got)
	}
}

// A sha word has a letter and a digit (store.bind's rule): "acceded" is a word, not a sha (P3 10).
func TestAnEnglishWordIsNoSha(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("")
	x.run()
	x.q("update item set sha = 'acceded12'")
	appendFile(t, filepath.Join(x.home, "bus", "demo.log"),
		"2026-12-08T10:30 VERIFIED demo:qa -> demo:lead — the owner acceded · 41 passed\n")
	x.run()
	if got := x.itemRow()[6]; got != "open" {
		t.Fatalf("state %s: an English word matched the sha", got)
	}
}

// A bad refs row is a warning and is skipped; the run and the other verdicts go on (P3 7).
func TestABadRefsRowIsSkipped(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("")
	x.run()
	x.q("insert into event (ts, project, kind, actor, refs, text, source_key) values" +
		" ('2026-12-08T23:00:00Z', 'demo', 'verified', 'qa', 'not json', 'B4', 'bad:1')")
	appendFile(t, filepath.Join(x.home, "bus", "demo.log"), "2026-12-08T10:40 VERIFIED demo:qa -> demo:lead — B4 · ok\n")
	st := x.run()
	if got := x.itemRow()[6]; got != "accepted" || st.Status != "complete" {
		t.Fatalf("state %s, run %s %v", got, st.Status, st.PartialBecause)
	}
	if !strings.Contains(strings.Join(st.Warnings, "\n"), "1 VERIFIED or FAIL lines have refs that are no JSON") {
		t.Fatalf("no warning for the bad refs: %v", st.Warnings)
	}
}
