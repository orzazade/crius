package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/testutil"
)

func goodQuestion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "ownerask", "testdata", "good-question.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A NEED-OWNER that assumes the owner followed the work is refused, and the refusal names each missing part (docs/RULES.md
// §4; owner 12-12: "telling quote wont fix it"). The text is a real Quotes ask of 12-11 23:57.
func TestAShortNeedOwnerIsRefused(t *testing.T) {
	_, log := setup(t)
	text := "Q9 row 56 box code is only on J5 branch (PR 907, parked): A fix layout there, 1 commit (pick), B wait for J5 merge."
	rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED-OWNER", "quotes:issues", "crius:lead", text)
	if rc != 2 || busText(t, log) != "" {
		t.Fatalf("rc=%d errs=%q bus=%q", rc, errs, busText(t, log))
	}
	for _, part := range []string{"What it is about:", "What happened:", "Options:", "My pick:", "RULES.md §4"} {
		if !strings.Contains(errs, part) {
			t.Errorf("the refusal does not name %q:\n%s", part, errs)
		}
	}
}

// A bus line holds 300 characters, so the question lives in a .md file the line names; a path relative to
// ~/.crius/state is found, as Quotes wrote it on 12-12 02:25.
func TestANeedOwnerNamingAGoodQuestionFileIsPosted(t *testing.T) {
	home, log := setup(t)
	testutil.Write(t, filepath.Join(home, "state", "tickets", "q", "QUESTION.md"), goodQuestion(t))
	text := "Tell the backend team about orders that hang forever? Full question: tickets/q/QUESTION.md. A send (pick), B don't."
	if rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED-OWNER", "quotes:issues", "crius:lead", text); rc != 0 ||
		!strings.Contains(busText(t, log), "NEED-OWNER quotes:issues -> crius:lead — "+text) {
		t.Fatalf("rc=%d errs=%q bus=%q", rc, errs, busText(t, log))
	}
}

func TestANeedOwnerNamingAThinQuestionFileIsRefused(t *testing.T) {
	home, log := setup(t)
	testutil.Write(t, filepath.Join(home, "state", "q", "Q9.md"), "Q9 row 56: A fix on J5 (pick), B wait.\n")
	rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED-OWNER", "quotes:issues", "crius:lead", "Q9: see q/Q9.md")
	if rc != 2 || busText(t, log) != "" || !strings.Contains(errs, "Q9.md") || !strings.Contains(errs, "What it is about:") {
		t.Fatalf("rc=%d errs=%q bus=%q", rc, errs, busText(t, log))
	}
}

// Other types are not checked: a NEED to a lead is between agents.
func TestANeedToALeadIsNotChecked(t *testing.T) {
	_, log := setup(t)
	if rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED", "quotes:issues", "crius:lead", "Q9: A or B?"); rc != 0 {
		t.Fatalf("rc=%d errs=%q", rc, errs)
	}
}

// A path relative to the poster's own folder is refused: Crius builds the owner's card on the Mac from the crius home,
// where such a path means nothing (review round 2, P2).
func TestAQuestionFileRelativeToTheWorkingFolderIsRefused(t *testing.T) {
	_, log := setup(t)
	wd := t.TempDir()
	testutil.Write(t, filepath.Join(wd, "docs", "QUESTION.md"), goodQuestion(t))
	t.Chdir(wd)
	rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED-OWNER", "quotes:issues", "crius:lead", "Stuck orders? Full question: docs/QUESTION.md")
	if rc != 2 || !strings.Contains(errs, "docs/QUESTION.md: not found") || busText(t, log) != "" {
		t.Fatalf("rc=%d errs=%q bus=%q", rc, errs, busText(t, log))
	}
	if rc, errs := post(t, at("2026-12-12T03:00"), log, "NEED-OWNER", "quotes:issues", "crius:lead",
		"Stuck orders? Full question: "+filepath.Join(wd, "docs", "QUESTION.md")); rc != 0 {
		t.Fatalf("absolute path: rc=%d errs=%q", rc, errs)
	}
}
