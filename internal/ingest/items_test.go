package ingest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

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
	text := "2026-12-01T10:00 DONE demo:builder -> crius:lead — B4 export button sha=abc1234 · evidence: " + ev + "\n"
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
	x.busItem("small", "2026-12-01T10:30 VERIFIED demo:qa -> demo:lead — B4 · clean checkout abc1234, 41 passed")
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
	x.busItem("", "2026-12-01T10:30 VERIFIED crius:lead -> demo:lead — abc1234 · re-ran go test, 41 passed")
	x.run()
	if got := fmt.Sprint(x.q("select item, reviewer from acceptance")); got != "[[demo#1 crius:lead]]" {
		t.Fatalf("acceptance %s", got)
	}
}

func TestTheBuildersOwnVerifiedAcceptsNothing(t *testing.T) {
	x := newIC(t, cfg{})
	x.busItem("", "2026-12-01T10:30 VERIFIED demo:builder -> demo:lead — B4 · my own re-run, 41 passed",
		"2026-12-01T10:31 VERIFIED demo:dev -> demo:lead — B4 · a peer check")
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
		"2026-12-01T09:00 VERIFIED demo:qa -> demo:lead — B4 · an older B4\n")
	x.busItem("")
	x.run()
	if got := x.itemRow()[6]; got != "open" {
		t.Fatalf("state %s", got)
	}
}

func TestAMergeItemIsAcceptedOnlyByAMajorityOfThreeCheckers(t *testing.T) {
	pass := func(who string, min int) string {
		return fmt.Sprintf("2026-12-01T10:%02d VERIFIED %s -> demo:lead — B4 · 41 passed", min, who)
	}
	fail := func(who string, min int) string {
		return fmt.Sprintf("2026-12-01T10:%02d FAIL %s -> demo:lead — B4 FAIL on abc1234: export empty", min, who)
	}
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"two passes", []string{pass("demo:qa", 10), pass("crius:lead", 11)}, "open"},
		{"2 pass 1 fail", []string{pass("demo:qa", 10), fail("demo:qa2", 11), pass("crius:lead", 12)}, "accepted"},
		{"1 pass 2 fail", []string{fail("demo:qa", 10), pass("demo:qa2", 11), fail("crius:lead", 12)}, "open"},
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
	x.busItem("merge", "2026-12-01T10:10 VERIFIED demo:qa -> demo:lead — B4 · 41 passed",
		"2026-12-01T10:11 FAIL demo:qa2 -> demo:lead — B4 FAIL: export empty",
		"2026-12-01T10:12 VERIFIED crius:lead -> demo:lead — abc1234 · 41 passed")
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
