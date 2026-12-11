package ownerask

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// says reports whether one of ps names part and holds every word of want.
func says(ps []Problem, part string, want ...string) bool {
	for _, p := range ps {
		if !strings.Contains(string(p), part) {
			continue
		}
		ok := true
		for _, w := range want {
			ok = ok && strings.Contains(string(p), w)
		}
		if ok {
			return true
		}
	}
	return false
}

// The question the Quotes team wrote on 12-12 after the owner's "explain it like to someone who was not there"
// (names of other teams replaced): it must pass as it is.
func TestTheGoodQuestionPasses(t *testing.T) {
	if ps := Check(fixture(t, "good-question.md")); ps != nil {
		t.Fatalf("the good question failed:\n%s", Say(ps))
	}
}

// Real NEED-OWNER texts of 12-04 to 12-12 that the owner could not read without having followed the work: each fails,
// and the refusal names every missing part so the writer knows what to add.
func TestRealShortAsksFail(t *testing.T) {
	n := 0
	for _, l := range strings.Split(fixture(t, "bad-asks.txt"), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		name, text, _ := strings.Cut(l, "\t")
		n++
		ps := Check(text)
		for _, part := range []string{"What it is about:", "What happened:", "Options:", "My pick:"} {
			if !says(ps, part, "missing") {
				t.Errorf("%s: no problem says %q is missing; got:\n%s", name, part, Say(ps))
			}
		}
	}
	if n < 3 {
		t.Fatalf("only %d real asks in the fixture", n)
	}
}

// swap replaces old in the good question; the test fails if old is not there, so a fixture edit cannot make it pass.
func swap(t *testing.T, old, new string) string {
	t.Helper()
	q := fixture(t, "good-question.md")
	if !strings.Contains(q, old) {
		t.Fatalf("fixture has no %q", old)
	}
	return strings.Replace(q, old, new, 1)
}

const goodAbout = "What it is about: placing orders. When a customer accepts a quote, our Quotes service sends the order to the order backend, and a\nthe order backend background job then writes the order into its Orders and OrderItems tables so it can be provisioned."

// "Row 47", "Q9 J5", a PR number or a sha say nothing to someone who was not there: they are not counted as words.
func TestAnAboutMadeOfIdsFails(t *testing.T) {
	for _, about := range []string{
		"What it is about: row 47, PR 9196, abc1234f, AB#98208, Q9, J5, ticket 98208, F-118.",
		"What it is about: the J5 thing.",
	} {
		ps := Check(swap(t, goodAbout, about))
		if !says(ps, "What it is about:", "plain words") {
			t.Errorf("%q: got:\n%s", about, Say(ps))
		}
	}
}

// The label may be bold or a heading, any case.
func TestLabelsMayBeBoldOrHeadings(t *testing.T) {
	q := swap(t, "What it is about:", "**What it is about:**")
	q = strings.Replace(q, "What happened:", "## What happened\n", 1)
	q = strings.Replace(q, "Options:", "### options", 1)
	q = strings.Replace(q, "My pick:", "**My pick**:", 1)
	if ps := Check(q); ps != nil {
		t.Fatalf("got:\n%s", Say(ps))
	}
}

func TestWhatHappenedNamesWhereItCameFrom(t *testing.T) {
	const old = "What happened: on 11 Dec"
	q := swap(t, old, "What happened: the order hangs and nobody can move it, which is bad for customers waiting.\n\nLater: on 11 Dec")
	// cut the old happened part away, so only the sourceless one is left
	i, j := strings.Index(q, "Later:"), strings.Index(q, "Options:")
	q = q[:i] + q[j:]
	if ps := Check(q); !says(ps, "What happened:", "came from") {
		t.Fatalf("got:\n%s", Say(ps))
	}
}

func TestOptionsAreOneToThreeRealSentences(t *testing.T) {
	more := swap(t, "\nMy pick:", "D. Wait a week and ask the order backend team in their own planning meeting instead.\n\nMy pick:")
	if ps := Check(more); !says(ps, "Options:", "at most 3") {
		t.Errorf("4 options: got:\n%s", Say(ps))
	}
	short := swap(t, "B. Do not send. Nothing changes; the next failed order on any environment hangs the same way and someone has to find it again.", "B. Do not send.")
	if ps := Check(short); !says(ps, "Options:", "B") {
		t.Errorf("short option: got:\n%s", Say(ps))
	}
	none := swap(t, "Options:", "Options: the ones below.\nThese:")
	none = strings.NewReplacer("\nA. ", "\n- ", "\nB. ", "\n- ", "\nC. ", "\n- ").Replace(none)
	if ps := Check(none); !says(ps, "Options:", "A.") {
		t.Errorf("no lettered options: got:\n%s", Say(ps))
	}
}

func TestMyPickNamesAnOptionAndWhy(t *testing.T) {
	const old = "My pick: A, because the bug can hang real customer orders and the fix is small and already described."
	for pick, want := range map[string]string{
		"My pick: the first one, it is the safest for the customers we have.": "name",
		"My pick: D, because it is the safest for the customers we have.":     "D",
		"My pick: A.": "why",
	} {
		if ps := Check(swap(t, old, pick)); !says(ps, "My pick:", want) {
			t.Errorf("%q: got:\n%s", pick, Say(ps))
		}
	}
	if ps := Check(swap(t, old, "My pick: option B, as nothing on our side changes and they may not want it.")); ps != nil {
		t.Errorf("option B with a reason: got:\n%s", Say(ps))
	}
}

// A bus line is 300 characters at most, too short for a question that stands alone: the line names a .md file that
// holds it (Quotes 12-12 02:25 named tickets/…/QUESTION-….md, relative to ~/.crius/state).
func TestAQuestionFileCanCarryTheQuestion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".crius", "state")
	good, bad := filepath.Join(state, "tickets", "q", "QUESTION.md"), filepath.Join(state, "tickets", "q", "SHORT.md")
	for p, body := range map[string]string{good: fixture(t, "good-question.md"), bad: "Q9: A or B?"} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dirs := []string{t.TempDir(), state}
	for _, text := range []string{
		"Tell the backend team about stuck orders? Full question: tickets/q/QUESTION.md. A send (pick), B don't.",
		"Full question in " + good + ".",
		"Full question in ~/.crius/state/tickets/q/QUESTION.md",
		"Full question in `tickets/q/QUESTION.md`",
	} {
		if ps := CheckWithFile(text, dirs); ps != nil {
			t.Errorf("%q: got:\n%s", text, Say(ps))
		}
	}
	if ps := CheckWithFile("Q9: see tickets/q/SHORT.md", dirs); !says(ps, "SHORT.md", "What it is about:", "missing") {
		t.Errorf("a short file: got:\n%s", Say(ps))
	}
	if ps := CheckWithFile("Q9: see tickets/q/GONE.md", dirs); !says(ps, "GONE.md", "not found") {
		t.Errorf("a missing file: got:\n%s", Say(ps))
	}
	if ps := CheckWithFile("Q9: A or B?", dirs); !says(ps, ".md") || !says(ps, "What it is about:", "missing") {
		t.Errorf("no file: got:\n%s", Say(ps))
	}
}

func goodAsk() []Question {
	return []Question{{
		Question: "Quotes, placing orders: on 11 Dec the QA tester found an order that hangs forever (her comment on " +
			"ticket 1001, screenshot qa-53-58/row53-img0.png). The cause is a small bug in the order backend's error " +
			"handling. Should we send them the drafted note qa-53-58/BACKEND-NOTE-DRAFT.md?",
		Options: []Option{
			{"Send it (Recommended)", "A future failed order shows as failed and can be retried; costs them a few minutes."},
			{"Do not send", "Nothing changes, and the next failed order hangs the same way until someone finds it."},
		},
	}}
}

func TestAGoodAskUserQuestionPasses(t *testing.T) {
	if ps := CheckAsk(goodAsk()); ps != nil {
		t.Fatalf("got:\n%s", Say(ps))
	}
}

func TestAnUnclearAskUserQuestionIsNamed(t *testing.T) {
	short := goodAsk()
	short[0].Question = "Q9 row 56: fix layout on J5 or wait for merge? See tickets/1001."
	if ps := CheckAsk(short); !says(ps, "question", "30 words") {
		t.Errorf("short: got:\n%s", Say(ps))
	}
	nosrc := goodAsk()
	nosrc[0].Question = "Quotes, placing orders: an order can hang forever when the order backend cannot write it and its " +
		"error handling fails too. The cause is a small bug on their side. Should we tell the order backend team " +
		"about it so they can fix it soon?"
	if ps := CheckAsk(nosrc); !says(ps, "source") {
		t.Errorf("no source: got:\n%s", Say(ps))
	}
	thin := goodAsk()
	thin[0].Options[1].Description = "Nothing changes."
	if ps := CheckAsk(thin); !says(ps, "Do not send", "8 words") {
		t.Errorf("thin option: got:\n%s", Say(ps))
	}
	nopick := goodAsk()
	nopick[0].Options[0].Label = "Send it"
	if ps := CheckAsk(nopick); !says(ps, "(Recommended)") {
		t.Errorf("no pick: got:\n%s", Say(ps))
	}
}

// Review of the first cut, P2-2: "I" and a lower-case "a" are words, not options.
func TestAPickInPlainSentencesIsRead(t *testing.T) {
	const old = "My pick: A, because the bug can hang real customer orders and the fix is small and already described."
	for _, pick := range []string{
		"My pick: I'd go with A, because the bug can hang real customer orders.",
		"My pick: I recommend B, as nothing on our side changes and they may not want it.",
	} {
		if ps := Check(swap(t, old, pick)); ps != nil {
			t.Errorf("%q: got:\n%s", pick, Say(ps))
		}
	}
	if ps := Check(swap(t, old, "My pick: a quick fix, since the bug can hang real customer orders.")); !says(ps, "My pick:", "name") {
		t.Errorf("a lower-case a: got:\n%s", Say(ps))
	}
}

// Review P2-4: label words inside the background do not take the parts from the labelled lines below.
func TestLabelWordsInsideTheBackgroundAreNotParts(t *testing.T) {
	q := swap(t, "Writing the order failed.", "Writing the order failed. We see two options: send or not. The reviewer's recommendation: retry.")
	if ps := Check(q); ps != nil {
		t.Fatalf("got:\n%s", Say(ps))
	}
}

// Review P3: a heading with more after the label, a curly apostrophe, a bold mark with a dash, "(recommended)".
func TestLooserLabelsAndMarks(t *testing.T) {
	q := swap(t, "What it is about:", "What it’s about:")
	q = strings.Replace(q, "Options:", "## Options (pick one)", 1)
	q = strings.NewReplacer("\nA. ", "\n**A** — ", "\nB. ", "\n**B** — ", "\nC. ", "\n**C** — ").Replace(q)
	if ps := Check(q); ps != nil {
		t.Fatalf("got:\n%s", Say(ps))
	}
	if ps := Check(swap(t, "My pick:", "## Pick up the pieces\nMy pick:")); ps != nil {
		t.Fatalf("a heading that only starts with a label word: got:\n%s", Say(ps))
	}
	low := goodAsk()
	low[0].Options[0].Label = "Send it (recommended)"
	if ps := CheckAsk(low); ps != nil {
		t.Fatalf("lower-case recommended: got:\n%s", Say(ps))
	}
}

// Review P2-3: a text that names a .md file which is missing or thin still says which of its own parts are missing.
func TestANamedFileDoesNotHideTheTextsOwnGaps(t *testing.T) {
	ps := CheckWithFile("Merge plan (MERGE-LIST.md): 9 PRs conflict in a chain. Q11: A prepare all now (pick); B one at a time.", []string{t.TempDir()})
	if !says(ps, "MERGE-LIST.md", "not found") || !says(ps, "What it is about:", "missing") || !says(ps, "My pick:", "missing") {
		t.Fatalf("got:\n%s", Say(ps))
	}
}

func TestParseGivesThePartsAndThePick(t *testing.T) {
	p := Parse(fixture(t, "good-question.md"))
	if p.Pick != "A" || len(p.Choices) != 3 || p.Choices[1].Mark != "B" || !strings.HasPrefix(p.Choices[1].Text, "Do not send.") ||
		!strings.HasPrefix(p.About, "placing orders.") || !strings.Contains(p.Happened, "row53-img0.png") || strings.Contains(p.About, "\n") {
		t.Fatalf("%+v", p)
	}
}

// Bulleted options ("- A. …") keep no stray dash of the next bullet (review round 2, P3).
func TestBulletedChoicesHaveNoStrayDash(t *testing.T) {
	q := strings.NewReplacer("\nA. ", "\n- A. ", "\nB. ", "\n- B. ", "\nC. ", "\n- C. ").Replace(fixture(t, "good-question.md"))
	for _, c := range Parse(q).Choices {
		if strings.HasSuffix(c.Text, "-") {
			t.Errorf("%s: %q", c.Mark, c.Text)
		}
	}
}
