package ownerqueue

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func busLines(t *testing.T, h, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h, "bus", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// B6: "blocks: …" on a NEED-OWNER line is what the row holds up, as "unblocks: …" is (5 live lines wrote "Blocks:").
func TestABlocksPartIsWhatTheRowUnblocks(t *testing.T) {
	h := home(t, map[string]string{"importer.log": "2026-10-30T13:40 NEED-OWNER importer:lead -> crius — Sign in to the demo portal again. Blocks: the nightly import\n"})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := open(t, q)
	if len(rows) != 1 || rows[0].Unblocks != "the nightly import" || rows[0].Do != "Sign in to the demo portal again." {
		t.Fatalf("want unblocks %q from the blocks part, got %+v", "the nightly import", rows)
	}
}

// B6: a question the owner answered already is not opened again: the repeat is recorded against the answered row, the
// asker gets the earlier answer on its own log, and the repeat is counted. Another project asking the same opens a row.
func TestARepeatOfAnAnsweredQuestionIsRefusedAndAnsweredBack(t *testing.T) {
	h := home(t, map[string]string{
		"importer.log": "2026-10-30T09:00 NEED-OWNER importer:lead -> crius — Pick A or C for the CSV mapping (2026-10-30). options: A | C\n",
		"crius.log":    "2026-10-30T09:30 ANSWER crius:lead -> importer:lead — [queue q1] owner: A\n",
	})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "importer.log", "2026-10-30T11:00 NEED-OWNER importer:m2 -> crius — pick a or C,  for the csv mapping (2026-10-30)? options: A | C\n")
	appendTo(t, h, "billing.log", "2026-10-30T11:05 NEED-OWNER billing:lead -> crius — Pick A or C for the CSV mapping\n")
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := open(t, q)
	if len(rows) != 1 || rows[0].From != "billing" {
		t.Fatalf("want only billing's row open (importer's repeat refused), got %+v", rows)
	}
	var rep *Row
	for i := range q.Rows {
		if q.Rows[i].State == Repeat {
			rep = &q.Rows[i]
		}
	}
	if rep == nil || rep.RepeatOf != "q1" || rep.Answer != "owner: A" || rep.From != "importer" {
		t.Fatalf("want a repeat row of q1 with its answer, got %+v", q.Rows)
	}
	if n := q.Repeats(); n != 1 {
		t.Fatalf("want 1 repeat counted, got %d", n)
	}
	lines := busLines(t, h, "importer.log")
	last := lines[len(lines)-1]
	if !strings.Contains(last, " ANSWER crius:lead -> importer:m2 — ") || !strings.Contains(last, "[queue q1]") || !strings.Contains(last, "owner: A") {
		t.Fatalf("want the earlier answer posted back to importer:m2, last line %q", last)
	}
	// a second read tells nothing twice
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	if again := busLines(t, h, "importer.log"); len(again) != len(lines) {
		t.Fatalf("the answer was posted again: %q", again[len(lines):])
	}
}

// B6: the asker clears its own blocker: a DONE or INFO line from the row's project opening with "[queue qN]" closes the
// row as withdrawn with the line's text as the reason. Another project's tag closes nothing.
func TestTheAskersTagClosesItsRowAsWithdrawn(t *testing.T) {
	h := home(t, map[string]string{"quotes.log": "2026-10-30T09:00 NEED-OWNER quotes:m1 -> crius — Renew the test seller session\n" +
		"2026-10-30T09:01 NEED-OWNER quotes:m1 -> crius — Approve the walk plan\n"})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "quotes.log", "2026-10-30T10:00 INFO quotes:m1 -> crius — [queue q1] no longer holds: the personas replaced the session\n")
	appendTo(t, h, "other.log", "2026-10-30T10:01 DONE other:lead -> crius — [queue q2] no longer holds\n")
	// review of B6, P2: the asker's tagged update (live: "[queue q115] round 2 at --budget 65 …") clears nothing
	appendTo(t, h, "quotes.log", "2026-10-30T10:02 INFO quotes:m1 -> crius — [queue q2] more detail: the plan has 3 walks\n")
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	if r := q.Rows[0]; r.State != Withdrawn || r.Answer != "no longer holds: the personas replaced the session" || r.AnsweredBy != "quotes:m1" {
		t.Fatalf("want q1 withdrawn by its asker with the reason, got %+v", r)
	}
	if r := q.Rows[1]; r.State != Open {
		t.Fatalf("another project's tag or the asker's update closed q2: %+v", r)
	}
}

// B6: a row is carded once: Card marks it, and a second Card says so and changes nothing.
func TestCardMarksARowOnce(t *testing.T) {
	h := home(t, map[string]string{"quotes.log": "2026-10-30T09:00 NEED-OWNER quotes:lead -> crius — Approve the walk plan\n"})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	if prev, err := Card(h, now, "q1"); err != nil || prev != "" {
		t.Fatalf("first card: prev %q err %v", prev, err)
	}
	if prev, err := Card(h, now.Add(5*60e9), "q1"); err != nil || prev != "2026-10-30T14:00" {
		t.Fatalf("want the second card to name the first (2026-10-30T14:00), got %q err %v", prev, err)
	}
}

// Review of B6, P1: a repeat whose post the bus refuses never stops the queue, and no answer is posted twice. A log that
// is a copy of another machine's bus gets it on crius.log; an answer with a carriage return is posted on one line.
func TestARefusedRepeatPostNeverStopsTheQueue(t *testing.T) {
	h := home(t, map[string]string{
		"a-first.log": "2026-10-30T09:00 NEED-OWNER importer:lead -> crius — Pick A or C for the mapping\n" +
			"2026-10-30T09:01 NEED-OWNER axi:leader -> crius — May I restart the box\n" +
			"2026-10-30T09:02 NEED-OWNER billing:lead -> crius — Pick the bank\n",
		"crius.log": "2026-10-30T09:30 ANSWER crius:lead -> importer:lead — [queue q1] owner: A\n2026-10-30T09:31 ANSWER crius:lead -> axi:leader — [queue q2] owner: yes\n",
	})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	if err := Answer(h, now, "q3", "the green one\r\nnot the red one", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, "bus", "axi.log.remote"), []byte("post with the box wrapper\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "importer.log", "2026-10-30T11:00 NEED-OWNER importer:lead -> crius — Pick A or C for the mapping\n")
	appendTo(t, h, "axi.log", "2026-10-30T11:01 NEED-OWNER axi:leader -> crius — May I restart the box\n")
	appendTo(t, h, "billing.log", "2026-10-30T14:01 NEED-OWNER billing:lead -> crius — Pick the bank\n")
	q, err := List(h, now.Add(5*60e9))
	if err != nil {
		t.Fatalf("a refused post stopped the queue: %v", err)
	}
	if n := q.Repeats(); n != 3 {
		t.Fatalf("want 3 repeats, got %d: %+v", n, q.Rows)
	}
	for _, r := range q.Rows {
		if r.State == Repeat && (r.Told == "" || strings.HasPrefix(r.Told, "not told")) {
			t.Fatalf("%s not told: %q", r.ID, r.Told)
		}
	}
	crius := busLines(t, h, "crius.log")
	if last := crius[len(crius)-1]; !strings.Contains(last, "-> axi:leader — Repeat of [queue q2]") {
		t.Fatalf("want axi's answer on crius.log, its own log being a remote copy; last line %q", last)
	}
	billing := busLines(t, h, "billing.log")
	if last := billing[len(billing)-1]; !strings.Contains(last, "the green one  not the red one") {
		t.Fatalf("want the answer on one line, last line %q", last)
	}
	sizes := map[string]int{}
	for _, l := range []string{"importer.log", "crius.log", "billing.log"} {
		sizes[l] = len(busLines(t, h, l))
	}
	if _, err := List(h, now.Add(10*60e9)); err != nil {
		t.Fatal(err)
	}
	for l, n := range sizes {
		if got := len(busLines(t, h, l)); got != n {
			t.Fatalf("%s: an answer was posted again (%d lines, then %d)", l, n, got)
		}
	}
}

// Review 2 of B6, P1: a match is a repeat only while the owner's answer is under a day old. An older answer opens the
// new ask as a normal row, the earlier answer kept as context ("env004 down since 12-05" answered "done" is no answer
// to "env004 down since 12-12").
func TestAnAnswerOlderThanADayOpensTheNewAskWithItAsContext(t *testing.T) {
	h := home(t, map[string]string{
		"env.log":   "2026-10-28T09:00 NEED-OWNER env:lead -> crius — env004 down since 10-28, switch envhub on\n",
		"crius.log": "2026-10-28T09:30 ANSWER crius:lead -> env:lead — [queue q1] owner: done\n",
	})
	if err := Init(h, "2026-10-28T00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "env.log", "2026-10-30T13:00 NEED-OWNER env:lead -> crius — env004 down since 10-30, switch envhub on\n")
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := open(t, q)
	if q.Repeats() != 0 || len(rows) != 1 || rows[0].Earlier != "you answered on 2026-10-28T09:30: owner: done" {
		t.Fatalf("want the new ask open with the 2-day-old answer as context and no repeat, got %d repeats, %+v", q.Repeats(), q.Rows)
	}
}

// Review 2 of B6, P2: a failed post never fails the list read: the row says why it was not told.
func TestATellFailureNeverFailsTheList(t *testing.T) {
	defer func(f func(string, string, string) error) { appendLine = f }(appendLine)
	appendLine = func(string, string, string) error { return errors.New("disk full") }
	h := home(t, map[string]string{
		"a-first.log": "2026-10-30T09:00 NEED-OWNER importer:lead -> crius — Pick A or C\n",
		"crius.log":   "2026-10-30T09:30 ANSWER crius:lead -> importer:lead — [queue q1] owner: A\n",
	})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "importer.log", "2026-10-30T11:00 NEED-OWNER importer:lead -> crius — Pick A or C\n")
	q, err := List(h, now)
	if err != nil {
		t.Fatalf("a failed post failed the list read: %v", err)
	}
	if r := q.Rows[1]; r.State != Repeat || r.Told != "not told: disk full" {
		t.Fatalf("want q2 a repeat marked %q, got %+v", "not told: disk full", r)
	}
}

// Review 2 of B6, P2: when the save after a good post fails, the next read does not post again (the row was marked
// "telling" before the write).
func TestAFailedSaveAfterThePostNeverPostsAgain(t *testing.T) {
	h := home(t, map[string]string{
		"a-first.log": "2026-10-30T09:00 NEED-OWNER importer:lead -> crius — Pick A or C\n",
		"crius.log":   "2026-10-30T09:30 ANSWER crius:lead -> importer:lead — [queue q1] owner: A\n",
	})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(h, "state")
	defer os.Chmod(state, 0o755)
	defer func(f func(string, string, string) error) { appendLine = f }(appendLine)
	real := appendLine
	appendLine = func(home, log, line string) error {
		err := real(home, log, line)
		os.Chmod(state, 0o500) // the save after the post fails
		return err
	}
	appendTo(t, h, "importer.log", "2026-10-30T11:00 NEED-OWNER importer:lead -> crius — Pick A or C\n")
	if _, err := List(h, now); err == nil {
		t.Fatal("want the failed save said")
	}
	os.Chmod(state, 0o755)
	appendLine = real
	n := len(busLines(t, h, "importer.log"))
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(busLines(t, h, "importer.log")); got != n {
		t.Fatalf("the answer was posted again after the failed save (%d lines, then %d)", n, got)
	}
	if r := q.Rows[1]; !strings.HasPrefix(r.Told, "telling ") {
		t.Fatalf("want q2 marked telling, got %q", r.Told)
	}
}

// Review 2 of B6, P3: only the whole clearing phrase, then the end, ":" or " - ", clears a row.
func TestOnlyAWholeClearingPhraseClearsARow(t *testing.T) {
	var asks, tags []string
	texts := []string{
		"resolved",                       // q1: the end: clears
		"unblocked partly, still need X", // q2: open
		"unblocked - still need X",       // q3: " - " and more (review 3 of B6): open
		"no longer holds: the PR landed", // q4: ":": clears
		"resolved. Landed in develop",    // q5: ".": clears
		"unblocked,",                     // q6: "," at the end: clears
	}
	for i, text := range texts {
		asks = append(asks, fmt.Sprintf("2026-10-30T09:0%d NEED-OWNER quotes:m1 -> crius — Ask number %d\n", i, i+1))
		tags = append(tags, fmt.Sprintf("2026-10-30T10:0%d INFO quotes:m1 -> crius — [queue q%d] %s\n", i, i+1, text))
	}
	h := home(t, map[string]string{"quotes.log": strings.Join(asks, "")})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "quotes.log", strings.Join(tags, ""))
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range q.Rows {
		got = append(got, r.State)
	}
	if want := "withdrawn open open withdrawn withdrawn withdrawn"; strings.Join(got, " ") != want {
		t.Fatalf("want %s, got %s", want, strings.Join(got, " "))
	}
}

// Review 3 of B6, P2: dates and times stay in the question a repeat matches on: "down since 08:10" answered, then
// "down since 01:05" 17 h later is a new event and opens (the earlier answer kept as context).
func TestARepeatKeepsDatesAndTimes(t *testing.T) {
	h := home(t, map[string]string{
		"env.log":   "2026-10-29T08:20 NEED-OWNER env:lead -> crius — env004 down since 08:10, switch on?\n",
		"crius.log": "2026-10-29T08:30 ANSWER crius:lead -> env:lead — [queue q1] owner: done\n",
	})
	if err := Init(h, "2026-10-29T00:00"); err != nil {
		t.Fatal(err)
	}
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "env.log", "2026-10-30T01:30 NEED-OWNER env:lead -> crius — env004 down since 01:05, switch on?\n")
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := open(t, q)
	if q.Repeats() != 0 || len(rows) != 1 || rows[0].Earlier != "you answered on 2026-10-29T08:30: owner: done" {
		t.Fatalf("want the 01:05 ask open with the earlier answer as context, got %d repeats, %+v", q.Repeats(), q.Rows)
	}
}

// Review 3 of B6, P3: Reopen turns a repeat (stuck, or wrong) into a normal open question; another row is refused.
func TestReopenTurnsARepeatIntoAnOpenQuestion(t *testing.T) {
	defer func(f func(string, string, string) error) { appendLine = f }(appendLine)
	appendLine = func(string, string, string) error { return errors.New("disk full") }
	h := home(t, map[string]string{
		"a-first.log": "2026-10-30T09:00 NEED-OWNER importer:lead -> crius — Pick A or C\n",
		"crius.log":   "2026-10-30T09:30 ANSWER crius:lead -> importer:lead — [queue q1] owner: A\n",
	})
	if err := Init(h, "2026-10-30T00:00"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, h, "importer.log", "2026-10-30T11:00 NEED-OWNER importer:lead -> crius — Pick A or C\n")
	if _, err := List(h, now); err != nil {
		t.Fatal(err)
	}
	if err := Reopen(h, now, "q2"); err != nil {
		t.Fatal(err)
	}
	q, err := List(h, now)
	if err != nil {
		t.Fatal(err)
	}
	r := q.Rows[1]
	if r.State != Open || r.Answer != "" || r.Told != "" || r.RepeatOf != "" || r.Earlier != "you answered on 2026-10-30T09:30: owner: A" || q.Repeats() != 0 {
		t.Fatalf("want q2 open with the earlier answer as context, got %+v", r)
	}
	if err := Reopen(h, now, "q1"); err == nil || !strings.Contains(err.Error(), "q1 is answered, not a repeat") {
		t.Fatalf("want q1 refused, got %v", err)
	}
}
