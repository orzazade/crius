package score

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/testutil"
)

// bus writes one bus log per project in a scratch home and counts it.
func bus(t *testing.T, logs map[string]string) *Result {
	t.Helper()
	_, home := testutil.Temp(t)
	for name, text := range logs {
		testutil.Write(t, filepath.Join(home, "bus", name+".log"), strings.TrimLeft(text, "\n"))
	}
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func kinds(r *Result) map[string]int {
	m := map[string]int{}
	for _, c := range r.Checks {
		m[c.Kind]++
	}
	return m
}

func checked(r *Result) (n int) {
	for _, d := range r.Dones {
		if d.Checked {
			n++
		}
	}
	return n
}

func TestATicketCheckPassCountsAndChecksTheDone(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T10:00 DONE acme:builder -> acme:lead — ticket 91234 built, PR 4411
2026-11-30T11:00 INFO acme:lead -> crius:lead — ticket-check 91234: 14 of 14 checks passed
2026-11-30T11:05 INFO acme:lead -> crius:lead — ticket-check 91299: 13 of 14 checks passed
`})
	if k := kinds(r); k["ticket"] != 1 || len(r.Checks) != 1 {
		t.Fatalf("want one ticket check (a 13 of 14 run is no pass), got %v", r.Checks)
	}
	if c := r.Checks[0]; c.Project != "acme" || c.Key != "91234" || c.Date != "2026-11-30" {
		t.Fatalf("ticket check filed wrong: %+v", c)
	}
	if len(r.Dones) != 1 || checked(r) != 1 {
		t.Fatalf("the DONE naming ticket 91234 must be checked by its pass: %+v", r.Dones)
	}
}

func TestATeamQAVerifiedCounts(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T10:00 DONE acme:builder -> acme:lead — login page fixed, sha 3f9a1c2d
2026-11-30T12:00 VERIFIED acme:qa -> acme:lead — 3f9a1c2d · login walk 6/6 green
`})
	if k := kinds(r); k["team-qa"] != 1 || len(r.Checks) != 1 {
		t.Fatalf("want one team-qa check, got %v", r.Checks)
	}
	if checked(r) != 1 {
		t.Fatalf("the DONE must be checked by the QA line naming its sha: %+v", r.Dones)
	}
}

func TestABuildersOwnVerifiedDoesNotCount(t *testing.T) {
	r := bus(t, map[string]string{"zephyr": `
2026-11-30T10:00 DONE zephyr:builder -> zephyr:lead — cache layer, sha 7c1e0ab4
2026-11-30T10:05 VERIFIED zephyr:builder -> zephyr:lead — 7c1e0ab4 · my tests pass
2026-11-30T11:00 DONE zephyr:lead -> crius:lead — row Z-12 done, sha 99aa11bb
2026-11-30T11:05 VERIFIED zephyr:lead -> crius:lead — row Z-12 · 99aa11bb · checked
`})
	if len(r.Checks) != 0 || r.Self != 2 {
		t.Fatalf("a builder role and a lead re-checking its own DONE are self checks: checks %v, self %d", r.Checks, r.Self)
	}
	if checked(r) != 0 {
		t.Fatalf("no DONE may be checked by a self check: %+v", r.Dones)
	}
}

func TestADoneWithNoCheckIsUnchecked(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T09:00 VERIFIED crius:lead -> acme:lead — 5d6e7f80 · an earlier result
2026-11-30T10:00 DONE acme:builder -> acme:lead — export ready, sha 5d6e7f80
2026-11-30T10:30 DONE acme:builder -> acme:lead — notes tidied
`})
	if len(r.Dones) != 2 || checked(r) != 0 {
		t.Fatalf("a check before the DONE and no check at all leave both unchecked: %+v", r.Dones)
	}
}

func TestACriusLeadVerifiedCounts(t *testing.T) {
	r := bus(t, map[string]string{"crius": `
2026-11-30T12:00 VERIFIED crius:lead -> acme:lead — row A-7 · 1b2c3d4e · walked
`, "acme": `
2026-11-30T10:00 DONE acme:lead -> crius:lead — row A-7 done
`})
	if k := kinds(r); k["crius"] != 1 || len(r.Checks) != 1 || r.Checks[0].Project != "acme" {
		t.Fatalf("want one crius check filed under the project it checked, got %v", r.Checks)
	}
	if checked(r) != 1 {
		t.Fatalf("the DONE naming row A-7 must be checked: %+v", r.Dones)
	}
}

func TestAGatePassCounts(t *testing.T) {
	r := bus(t, map[string]string{"zephyr": `
2026-11-30T10:00 DONE zephyr:builder -> zephyr:lead — batch 4 merged at a1b2c3d4
2026-11-30T11:00 INFO zephyr:gate -> zephyr:lead — gate a1b2c3d4 batch 4: 120/0/3 green
2026-11-30T11:10 INFO zephyr:gate -> zephyr:lead — gate e5f6a7b8 batch 5 FAIL on lint, 118/0/3
2026-11-30T11:20 DONE zephyr:builder -> zephyr:lead — batch 6, gate 0c0d0e0f full run 90/0/1
`})
	if k := kinds(r); k["gate"] != 1 || len(r.Checks) != 1 {
		t.Fatalf("want one gate pass (one names FAIL, one is a DONE's own claim), got %v", r.Checks)
	}
	if len(r.Dones) != 2 || checked(r) != 1 {
		t.Fatalf("a DONE naming a passed gate sha is checked; one reporting its own 0-failure gate is not: %+v", r.Dones)
	}
}

func TestRowsGroupPerISOWeekAndProject(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-29T10:00 DONE acme:builder -> acme:lead — part one, sha 11aa22bb
2026-11-29T11:00 VERIFIED acme:qa -> acme:lead — 11aa22bb · ok
2026-11-30T10:00 DONE acme:builder -> acme:lead — part two, sha 33cc44dd
2026-11-30T10:05 DONE acme:builder -> acme:lead — part three
`, "zephyr": `
2026-11-30T10:00 DONE zephyr:lead -> crius:lead — thing
`})
	rows := Rows(r)
	got := map[string]Row{}
	for _, w := range rows {
		got[w.Week+" "+w.Project] = w
	}
	// 11-29 is a Sunday (ISO 2026-W48), 11-30 the Monday after (W49).
	if w := got["2026-W48 acme"]; w.Dones != 1 || w.Checked != 1 || w.Kinds["team-qa"] != 1 {
		t.Fatalf("W48 acme: %+v (all rows %+v)", w, rows)
	}
	if w := got["2026-W49 acme"]; w.Dones != 2 || w.Checked != 0 || len(w.Kinds) != 0 {
		t.Fatalf("W49 acme: %+v", w)
	}
	if w := got["2026-W49 zephyr"]; w.Dones != 1 {
		t.Fatalf("W49 zephyr: %+v", w)
	}
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %+v", rows)
	}
}

// With no record.db the token and quota columns say why they are missing; never a 0 that reads as "no spend".
func TestNoRecordStoreSaysNA(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-11-30T10:00 DONE acme:builder -> acme:lead — x\n")
	var b strings.Builder
	if err := Report(home, Options{}, &b); err != nil {
		t.Fatal(err)
	}
	if out := b.String(); !strings.Contains(out, "tokens: n/a: ") || !strings.Contains(out, "status questions: n/a: ") {
		t.Fatalf("missing n/a reasons:\n%s", out)
	}
}

// Owner asks are NEED-OWNER lines plus owner-queue rows that came from no bus line; escapes are filed by the project
// whose bus names their ticket most.
func TestOwnerAsksAndEscapes(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), `2026-11-30T10:00 NEED-OWNER acme:lead -> crius:lead — which login for 91234?
2026-11-30T10:10 INFO acme:lead -> crius:lead — 91234 again
`)
	testutil.Write(t, filepath.Join(home, "state", "owner-queue.jsonl"),
		`{"id":"q1","title":"a","from":"acme","opened":"2026-11-30T10:00","state":"open","log":"acme.log","line":"x"}
{"id":"q2","title":"b","from":"acme:lead","opened":"2026-12-01T09:00","state":"open","goal":"g"}
`)
	testutil.Write(t, filepath.Join(home, "state", "escapes.tsv"), "date\tticket\tpr\tfound_by\tcause\tcovering_test\n2026-12-02\t91234\t1\tqa\tx\tnone\n")
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Row{}
	for _, w := range Rows(r) {
		got[w.Week+" "+w.Project] = w
	}
	if w := got["2026-W49 acme"]; w.OwnerAsks != 2 || w.Escapes != 1 {
		t.Fatalf("want 2 owner asks (one bus line, one goal row; the bus row is not counted twice) and 1 escape: %+v", w)
	}
}

func TestASixDigitTicketPassCounts(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-12-01T10:00 DONE acme:builder -> acme:lead — ticket 100123 built
2026-12-01T11:00 INFO acme:lead -> crius:lead — ticket-check 100123: 14 of 14 checks passed
`})
	if k := kinds(r); k["ticket"] != 1 || checked(r) != 1 {
		t.Fatalf("a six-digit ticket's pass must count and check its DONE: checks %v, dones %+v", r.Checks, r.Dones)
	}
}

func TestPassesInFilesAndTranscripts(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), `2026-12-01T10:00 DONE acme:builder -> acme:lead — ticket 91111 built
2026-12-01T10:01 DONE acme:builder -> acme:lead — ticket 92222 built
2026-12-03T10:00 DONE acme:builder -> acme:lead — ticket 92222 polish
`)
	note := filepath.Join(home, "runs", "acme", "acme-ticketcheck.log")
	testutil.Write(t, note, "ticket-check 91111: 9 of 9 checks passed\n")
	day := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	if err := os.Chtimes(note, day, day); err != nil {
		t.Fatal(err)
	}
	// 23:30Z on 12-02 is 12-03 local east of UTC and 12-02 west of it: the day must be the local one either way
	at := time.Date(2026, 12, 2, 23, 30, 0, 0, time.UTC)
	testutil.Write(t, filepath.Join(home, "state", "playbook", "run", "s1.jsonl"),
		transcript(at, "t1", "Bash", "bun ticket-check --ticket 92222", "ticket-check 92222: 20 of 20 checks passed"))
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Passes["91111"]; p.First != "2026-12-02" || p.Project != "acme" {
		t.Fatalf("a pass in a run file is dated by the file's day: %+v", p)
	}
	if p := r.Passes["92222"]; p.First != at.Local().Format("2006-01-02") {
		t.Fatalf("a transcript pass is dated by its local day: %+v", p)
	}
	// the 12-03 DONE of 92222 is after its last pass unless the local day of the pass is 12-03
	want := 2
	if at.Local().Format("2006-01-02") >= "2026-12-03" {
		want = 3
	}
	if checked(r) != want {
		t.Fatalf("want %d checked DONEs (one after the last pass stays unchecked), got %+v", want, r.Dones)
	}
}

func TestACheckAlreadyOnACriusVerifiedIsNotCountedTwice(t *testing.T) {
	r := bus(t, map[string]string{"zephyr": `
2026-11-30T11:00 INFO zephyr:gate -> zephyr:lead — gate a1b2c3d4 batch 4: 120/0/3 green
2026-11-30T11:30 INFO zephyr:lead -> crius:lead — ticket-check 93333: 8 of 8 checks passed
2026-11-30T12:00 VERIFIED crius:lead -> zephyr:lead — a1b2c3d4 · ticket 93333 · gate and ticket-check read
`})
	if k := kinds(r); k["crius"] != 1 || len(r.Checks) != 1 {
		t.Fatalf("the gate and the ticket pass the crius line names are one check, not three: %v", r.Checks)
	}
}

func TestRolesDecideSelfChecks(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T10:00 DONE acme:qa -> acme:lead — test plan written, sha 4e5f6a7b
2026-11-30T10:10 VERIFIED acme:qa -> acme:lead — 4e5f6a7b · plan walked
2026-11-30T10:20 VERIFIED acme:dev2 -> acme:lead — 4e5f6a7b · looks fine
`})
	if k := kinds(r); k["team-qa"] != 1 || r.Self != 1 {
		t.Fatalf("a qa role counts even on its own DONE's sha; a dev role never does: checks %v, self %d", r.Checks, r.Self)
	}
}

func TestAnEscapeWithNoTicketIsUnfiled(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-11-30T10:00 INFO acme:lead -> crius:lead — x\n")
	testutil.Write(t, filepath.Join(home, "state", "escapes.tsv"), "date\tticket\tpr\n2026-12-02\t\t1\n")
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Escapes) != 1 || r.Escapes[0].Project != "?" {
		t.Fatalf("an escape naming no ticket is filed under ?, not the busiest log: %+v", r.Escapes)
	}
}

func TestADatedLineOutsideTheGrammarIsCountedAsSkipped(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T10:00 DONE acme:builder -> acme:lead — fine
2026-11-30T10:01 CLEAR-READY acme:builder
`})
	if r.Skipped != 1 || len(r.Dones) != 1 {
		t.Fatalf("want 1 skipped line and 1 DONE: skipped %d, dones %+v", r.Skipped, r.Dones)
	}
}

// Review P1-1: only a role with "qa" in its name is team QA; any other non-Crius VERIFIED is a self or peer check.
func TestAPeerVerifiedWithoutQAInItsRoleIsASelfCheck(t *testing.T) {
	r := bus(t, map[string]string{"x": `
2026-11-30T10:00 DONE x:p5 -> x:lead — fixed login a1b2c3d
2026-11-30T10:05 VERIFIED x:p5 -> x:lead — re-ran login, works
`})
	if len(r.Checks) != 0 || r.Self != 1 || checked(r) != 0 {
		t.Fatalf("p5 re-running its own work is a self check: checks %v, self %d, dones %+v", r.Checks, r.Self, r.Dones)
	}
	r = bus(t, map[string]string{"x": `
2026-11-30T10:00 DONE x:p5 -> x:lead — fixed login a1b2c3d
2026-11-30T10:05 VERIFIED x:qa -> x:lead — a1b2c3d · login walk green
`})
	if k := kinds(r); k["team-qa"] != 1 || len(r.Checks) != 1 || checked(r) != 1 {
		t.Fatalf("a qa role naming the sha is team QA: checks %v, dones %+v", r.Checks, r.Dones)
	}
}

// Review P2-2: a gate or ticket pass a team-qa VERIFIED already names is one check, as with a crius one.
func TestACheckAlreadyOnATeamQAVerifiedIsNotCountedTwice(t *testing.T) {
	r := bus(t, map[string]string{"zephyr": `
2026-11-30T11:00 INFO zephyr:gate -> zephyr:lead — gate a1b2c3d4 batch 4: 120/0/3 green
2026-11-30T11:30 INFO zephyr:lead -> crius:lead — ticket-check 93333: 8 of 8 checks passed
2026-11-30T12:00 VERIFIED zephyr:qa -> zephyr:lead — a1b2c3d4 · ticket 93333 · gate and ticket-check read
`})
	if k := kinds(r); k["team-qa"] != 1 || len(r.Checks) != 1 {
		t.Fatalf("the gate and the ticket pass the team-qa line names are one check, not three: %v", r.Checks)
	}
}

// Review P2-3: a builder's own DONE words are no gate or ticket pass.
func TestAGateOrTicketPassInADoneLineIsNoCheck(t *testing.T) {
	r := bus(t, map[string]string{"zephyr": `
2026-11-30T10:00 DONE zephyr:builder -> zephyr:lead — gate abcd1234 ok 12/0/3
2026-11-30T10:10 DONE zephyr:builder -> zephyr:lead — ticket 94444 · ticket-check 94444: 9 of 9 checks passed
`})
	if len(r.Checks) != 0 || checked(r) != 0 || len(r.Passes) != 0 {
		t.Fatalf("passes claimed in DONE lines must not count: checks %v, dones %+v, passes %v", r.Checks, r.Dones, r.Passes)
	}
}

// Review P3: a ticket is filed by whole digit runs; 191234 does not name ticket 91234.
func TestATicketIsFiledByWholeDigitRunsOnly(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T11:00 INFO acme:lead -> crius:lead — ticket-check 91234: 5 of 5 checks passed
`, "zephyr": `
2026-11-30T10:00 INFO zephyr:lead -> zephyr:lead — size 191234 bytes
2026-11-30T10:01 INFO zephyr:lead -> zephyr:lead — size 912345 bytes
`})
	if p := r.Passes["91234"]; p.Project != "acme" {
		t.Fatalf("ticket 91234 filed under %q, want acme", p.Project)
	}
}

// Review P2-4: one seven-day window sampled with a reset a few seconds apart is one window, not two.
func TestWeekQuotaCountsAJitteredEpochOnce(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	const e = 1793440800
	if _, err := db.Exec(`create table quota(account text, login text, epoch integer, seven_day_pct real);
insert into quota values ('max','l1',?,70),('max','l1',?,60),('max','l1',?,40)`, e, e+30, e-7*24*3600); err != nil {
		t.Fatal(err)
	}
	wq, err := weekQuota(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := 0.0
	for _, w := range wq {
		sum += w.Pct
	}
	if math.Abs(sum-110) > 1e-9 {
		t.Fatalf("want 110%% over all weeks (70 for the jittered window, 40 for the one before), got %.2f%%: %+v", sum, wq)
	}
}

// report gives crius-score's text for home.
func report(t *testing.T, home string) string {
	t.Helper()
	var b strings.Builder
	if err := Report(home, Options{}, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// transcript gives a tool_use and its tool_result as two session transcript lines, as Claude Code writes them.
func transcript(at time.Time, id, tool, command, result string) string {
	ts := at.UTC().Format(time.RFC3339)
	return `{"type":"assistant","timestamp":"` + ts + `","message":{"content":[{"type":"tool_use","id":"` + id +
		`","name":"` + tool + `","input":{"command":"` + command + `","prompt":"` + command + `"}}]}}` + "\n" +
		`{"type":"user","timestamp":"` + ts + `","message":{"content":[{"type":"tool_result","tool_use_id":"` + id +
		`","content":[{"type":"text","text":"` + result + `"}]}]}}` + "\n"
}

// Re-check P1: a pass counts only from tool output: run logs, ticket-check*.txt files and tool_result transcript lines.
// A bus note (a long DONE's whole text), a handover and a transcript's own text are a builder's words.
func TestAPassOnlyCountsFromToolOutput(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-12-01T10:00 DONE acme:builder -> acme:lead — ticket 91234 built, see note\n")
	pass := func(n string) string { return "ticket-check " + n + ": 9 of 9 checks passed\n" }
	testutil.Write(t, filepath.Join(home, "bus", "notes", "acme-20261201T1000-ab12.txt"), pass("91234"))
	testutil.Write(t, filepath.Join(home, "state", "tickets", "91234", "handover.md"), pass("91234"))
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	testutil.Write(t, filepath.Join(home, "state", "playbook", "run", "s1.jsonl"),
		`{"type":"assistant","timestamp":"2026-12-01T10:00:00Z","message":{"content":[{"type":"text","text":"`+strings.TrimSpace(pass("91234"))+`"}]}}`+"\n"+
			transcript(at, "t1", "Bash", "bun ticket-check --ticket 93001", strings.TrimSpace(pass("93001"))))
	testutil.Write(t, filepath.Join(home, "state", "tickets", "93002", "ticket-check.txt"), pass("93002"))
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r.Passes["91234"]; has || checked(r) != 0 {
		t.Fatalf("a pass in a bus note, a handover or transcript text must not count: passes %v, dones %+v", r.Passes, r.Dones)
	}
	if _, has := r.Passes["93001"]; !has {
		t.Fatalf("a ticket-check tool_result transcript pass must count: %v", r.Passes)
	}
	if _, has := r.Passes["93002"]; !has {
		t.Fatalf("a ticket-check.txt pass must count: %v", r.Passes)
	}
}

// Follow-up P2-2: a transcript pass counts only in the result of a Bash command that runs ticket-check; a tail of a
// bus log or a subagent's report quoting one is not a run.
func TestATranscriptPassCountsOnlyFromATicketCheckCommand(t *testing.T) {
	_, home := testutil.Temp(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	testutil.Write(t, filepath.Join(home, "state", "playbook", "run", "s1.jsonl"),
		transcript(at, "t1", "Bash", "tail -5 ~/.crius/bus/acme.log", "ticket-check 93101: 9 of 9 checks passed")+
			transcript(at, "t2", "Agent", "check ticket 93102", "report: ticket-check 93102: 9 of 9 checks passed")+
			transcript(at, "t3", "Bash", "bun bin/ticket-check.ts --ticket 93103", "ticket-check 93103: 9 of 9 checks passed"))
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	_, tail := r.Passes["93101"]
	_, agent := r.Passes["93102"]
	_, run := r.Passes["93103"]
	if tail || agent || !run {
		t.Fatalf("want only the ticket-check command's pass (93103): %v", r.Passes)
	}
}

// Follow-up P3-3: only run logs named for ticket-check hold its passes; another run log quoting one does not count.
func TestOnlyTicketCheckRunLogsCount(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "runs", "acme-deploy-20261201.log"), "ticket-check 93201: 9 of 9 checks passed\n")
	testutil.Write(t, filepath.Join(home, "runs", "acme-93202-ticketcheck-20261201.log"), "ticket-check 93202: 9 of 9 checks passed\n")
	testutil.Write(t, filepath.Join(home, "runs", "acme-93203-ticket-check.log"), "ticket-check 93203: 9 of 9 checks passed\n")
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	_, other := r.Passes["93201"]
	_, a := r.Passes["93202"]
	_, b := r.Passes["93203"]
	if other || !a || !b {
		t.Fatalf("want 93202 and 93203 only: %v", r.Passes)
	}
}

// Follow-up P2-1: a file pass is dated by the file's time (the run's time); a date inside the file counts only on the
// summary line itself (an evidence line before it names a deploy time, not the run).
func TestAFilePassIsDatedByTheFileTime(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-12-01T10:00 INFO acme:lead -> acme:lead — 91111 91112\n")
	evid := filepath.Join(home, "runs", "acme", "a-ticketcheck.log")
	testutil.Write(t, evid, "PASS walk — newer than the deploy time 2026-11-28T09:00:00Z\nticket-check 91111: 9 of 9 checks passed\n")
	onLine := filepath.Join(home, "runs", "acme", "b-ticketcheck.log")
	testutil.Write(t, onLine, "2026-11-29T08:00 ticket-check 91112: 9 of 9 checks passed\n")
	day := time.Date(2026, 12, 2, 12, 0, 0, 0, time.Local)
	for _, p := range []string{evid, onLine} {
		if err := os.Chtimes(p, day, day); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Passes["91111"]; p.First != "2026-12-02" {
		t.Fatalf("want the file's day 2026-12-02, not the deploy time on an evidence line: %+v", p)
	}
	if p := r.Passes["91112"]; p.First != "2026-11-29" {
		t.Fatalf("want the date on the summary line, 2026-11-29: %+v", p)
	}
}

// Follow-up P2-3: a file that vanishes while the folder is read is skipped and noted; the rest is still read.
func TestAFileThatVanishesMidWalkIsSkippedAndNoted(t *testing.T) {
	_, home := testutil.Temp(t)
	gone := filepath.Join(home, "runs", "a-ticketcheck.log")
	testutil.Write(t, gone, "ticket-check 93301: 9 of 9 checks passed\n")
	testutil.Write(t, filepath.Join(home, "runs", "b-ticketcheck.log"), "ticket-check 93302: 9 of 9 checks passed\n")
	beforeRead = func(p string) {
		if p == gone {
			os.Remove(p)
		}
	}
	t.Cleanup(func() { beforeRead = func(string) {} })
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r.Passes["93302"]; !has || r.Vanished != 1 {
		t.Fatalf("want 93302 read and one vanished file: passes %v, vanished %d", r.Passes, r.Vanished)
	}
	testutil.Write(t, gone, "ticket-check 93301: 9 of 9 checks passed\n") // the report reads again
	if out := report(t, home); !strings.Contains(out, "files gone while read, skipped: 1") {
		t.Fatalf("missing vanished note:\n%s", out)
	}
}

// Re-check P2: a missing source is n/a, never a 0; an empty one that exists is 0.
func TestAMissingSourceSaysNA(t *testing.T) {
	_, home := testutil.Temp(t)
	out := report(t, home)
	for _, w := range []string{"checked results (all weeks): n/a: no bus dir " + filepath.Join(home, "bus"),
		"escapes: n/a: no " + filepath.Join(home, "state", "escapes.tsv"),
		"run logs: n/a: no runs dir " + filepath.Join(home, "runs"),
		"ticket files: n/a: no " + filepath.Join(home, "state", "tickets"),
		"transcripts: n/a: no " + filepath.Join(home, "state", "playbook", "run")} {
		if !strings.Contains(out, w) {
			t.Errorf("want %q in:\n%s", w, out)
		}
	}
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "")
	testutil.Write(t, filepath.Join(home, "state", "escapes.tsv"), "date\tticket\n")
	for _, d := range []string{"runs", filepath.Join("state", "tickets"), filepath.Join("state", "playbook", "run")} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	out = report(t, home)
	if strings.Contains(out, "n/a: no bus dir") || strings.Contains(out, "escapes: n/a") || strings.Contains(out, "run logs: n/a") ||
		strings.Contains(out, "ticket files: n/a") || strings.Contains(out, "transcripts: n/a") || !strings.Contains(out, "checked results (all weeks): 0 (") ||
		!strings.Contains(out, "escapes: 0") {
		t.Fatalf("existing empty sources are 0, not n/a:\n%s", out)
	}
}

// Re-check P3: escapes.tsv ticket fields are trimmed; a row with a bad date is skipped and noted.
func TestEscapeRowsAreTrimmedAndBadDatesNoted(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), "2026-11-30T10:00 INFO acme:lead -> crius:lead — 91234\n")
	testutil.Write(t, filepath.Join(home, "state", "escapes.tsv"),
		"date\tticket\tpr\n2026-12-02\t 91234 \t1\nyesterday\t91234\t1\n")
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Escapes) != 1 || r.Escapes[0].Project != "acme" || r.Escapes[0].Ticket != "91234" || r.BadEscapes != 1 {
		t.Fatalf("want one trimmed escape under acme and one bad row: %+v, bad %d", r.Escapes, r.BadEscapes)
	}
	if out := report(t, home); !strings.Contains(out, "escapes.tsv rows with a bad date, not counted: 1") {
		t.Fatalf("missing bad-row note:\n%s", out)
	}
}

// ticket-report runs ticket-check itself and refuses unless every check passes, so its output is a run too.
func TestATicketReportCommandsPassCounts(t *testing.T) {
	_, home := testutil.Temp(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	testutil.Write(t, filepath.Join(home, "state", "playbook", "run", "s1.jsonl"),
		transcript(at, "t1", "Bash", "bun ~/skills/ticket-path/bin/ticket-report.ts --ticket 93401", "ticket-check 93401: 9 of 9 checks passed"))
	r, err := Count(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := r.Passes["93401"]; !has {
		t.Fatalf("a ticket-report command's pass must count: %v", r.Passes)
	}
}

// One independence rule with ingest (store.Independent): a role that is qa, qa<digits> (separate QA agents on one
// team: qa1, qa2) or starts qa- is team QA; qaboss or squad is not.
func TestTeamQAIsARoleQAOrQADigitsOrQADash(t *testing.T) {
	r := bus(t, map[string]string{"acme": `
2026-11-30T10:00 DONE acme:builder -> acme:lead — login fix 4e5f6a7b
2026-11-30T10:10 VERIFIED acme:qa-2 -> acme:lead — 4e5f6a7b · walked
2026-11-30T10:20 VERIFIED acme:qa2 -> acme:lead — 4e5f6a7b · walked
2026-11-30T10:30 VERIFIED acme:qaboss -> acme:lead — 4e5f6a7b · walked
2026-11-30T10:40 VERIFIED acme:squad -> acme:lead — 4e5f6a7b · walked
`})
	if k := kinds(r); k["team-qa"] != 2 || r.Self != 2 {
		t.Fatalf("want qa-2 and qa2 counted, qaboss and squad self checks: checks %v, self %d", r.Checks, r.Self)
	}
}
