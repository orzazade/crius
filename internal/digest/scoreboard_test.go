package digest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/ingest"
	"github.com/orzazade/crius/internal/score"
)

func tok(n int64) *int64 { return &n }

// board is a scoreboard fixture: acme and bolt sent bus lines in 2026-W49, acme also in W48 and W46; old only in W47.
func board() *score.Board {
	return &score.Board{
		Rows: []score.Row{
			{Week: "2026-W46", Project: "acme", Dones: 2, Checked: 1, Kinds: map[string]int{"crius": 3}, Tokens: tok(6_000_000)},
			{Week: "2026-W47", Project: "old", Dones: 1, Kinds: map[string]int{"crius": 4}},
			{Week: "2026-W48", Project: "acme", Dones: 10, Checked: 5, Kinds: map[string]int{"crius": 5}},
			{Week: "2026-W49", Project: "acme", Dones: 4, Checked: 2, Kinds: map[string]int{"crius": 2, "ticket": 1}, OwnerAsks: 1,
				Tokens: tok(3_000_000)},
			{Week: "2026-W49", Project: "bolt", Dones: 2, Kinds: map[string]int{}},
		},
		Active:  map[string]bool{"2026-W46 acme": true, "2026-W47 old": true, "2026-W48 acme": true, "2026-W49 acme": true, "2026-W49 bolt": true},
		Missing: map[string]string{},
		BigContext: map[string]*score.Spend{"2026-W46 acme": {USD: 4, AboveUSD: 1}, "2026-W49 acme": {USD: 10, AboveUSD: 6},
			"2026-W49 ": {USD: 90, AboveUSD: 90}}, // no project: only in the all-teams share
	}
}

// section is the report's scoreboard section, from its title to the next blank line.
func section(t *testing.T, text string) string {
	t.Helper()
	i := strings.Index(text, "## Scoreboard")
	if i < 0 {
		t.Fatalf("no scoreboard section in\n%s", text)
	}
	s, _, _ := strings.Cut(text[i:], "\n\n")
	return s
}

// buildWith builds a report at at; compared is the week a saved report of this week already compared ("": none).
func buildWith(t *testing.T, b *score.Board, err error, compared string, at time.Time) *Report {
	t.Helper()
	in := input(nil, nil)
	in.Board, in.BoardErr, in.Compared = b, err, compared
	r, berr := Build(open(t), in, at)
	if berr != nil {
		t.Fatal(berr)
	}
	return r
}

var (
	wednesday = time.Date(2026, 12, 2, 18, 0, 0, 0, time.Local) // 2026-W49
	compared  = "2026-W48"                                      // the Monday report of W49 compared W48
)

// B8: one line per team with bus lines this or last ISO week, then a total over every team.
func TestScoreboardShowsEachActiveTeam(t *testing.T) {
	s := section(t, buildWith(t, board(), nil, compared, wednesday).Text)
	want := "## Scoreboard (2026-W49 so far; teams with bus lines this or last week)\n" +
		"  acme: checked 3 (last wk 5) · DONEs checked 50% · tok/checked 1.0M · ctx>100K 60% · asks 1 · escapes 0\n" +
		"  bolt: checked 0 (last wk 0) · DONEs checked 0% · tok/checked n/a · ctx>100K n/a · asks 0 · escapes 0\n" +
		"  all teams: checked 3 (last wk 5) · DONEs checked 33% · tok/checked 1.0M · ctx>100K 96% · asks 1 · escapes 0"
	if s != want {
		t.Fatalf("scoreboard:\n%s\nwant:\n%s", s, want)
	}
}

// B8: a source that does not exist prints n/a, never a 0 that reads as "none happened".
func TestScoreboardSaysNAForAMissingSource(t *testing.T) {
	b := board()
	b.Missing["escapes"] = "no /h/state/escapes.tsv"
	b.Missing["transcripts"] = "no /h/state/playbook/run"
	b.TokensNA = "n/a: no record.db at /h/state/record.db"
	b.Partial = []string{"bus lines outside the bus grammar not read: 2"}
	s := section(t, buildWith(t, b, nil, compared, wednesday).Text)
	for _, want := range []string{
		"  acme: checked 3 (last wk 5) · DONEs checked 50% · tok/checked n/a · ctx>100K n/a · asks 1 · escapes n/a\n",
		"  all teams: checked 3 (last wk 5) · DONEs checked 33% · tok/checked n/a · ctx>100K n/a · asks 1 · escapes n/a",
		"  gaps: tokens n/a: no record.db at /h/state/record.db · escapes n/a: no /h/state/escapes.tsv · ticket passes n/a: no /h/state/playbook/run · bus lines outside the bus grammar not read: 2",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "escapes 0") || strings.Contains(s, "tok/checked 0") {
		t.Fatalf("a missing source printed as 0:\n%s", s)
	}
	b = board()
	b.Missing["bus"] = "no bus dir /h/bus"
	if s := section(t, buildWith(t, b, nil, compared, wednesday).Text); !strings.Contains(s, "\n  n/a: no bus dir /h/bus") || strings.Contains(s, "checked 0") {
		t.Fatalf("no bus dir must make the board n/a:\n%s", s)
	}
}

// B8: at most maxTeams team lines; the rest are one line naming the full table.
func TestScoreboardOverflowNamesTheFullTable(t *testing.T) {
	b := &score.Board{Active: map[string]bool{}, Missing: map[string]string{}}
	for i := 1; i <= 9; i++ {
		p := fmt.Sprintf("t%d", i)
		b.Rows = append(b.Rows, score.Row{Week: "2026-W49", Project: p, Dones: i, Checked: i, Kinds: map[string]int{"crius": i}})
		b.Active["2026-W49 "+p] = true
	}
	s := section(t, buildWith(t, b, nil, compared, wednesday).Text)
	lines := strings.Split(s, "\n")
	if len(lines) != 9 || !strings.HasPrefix(lines[1], "  t9: checked 9") || !strings.HasPrefix(lines[6], "  t4: checked 4") ||
		lines[7] != "  +3 more teams (full table: crius-score)" || !strings.HasPrefix(lines[8], "  all teams: checked 45") {
		t.Fatalf("%d lines:\n%s", len(lines), s)
	}
}

// B8: the first report of an ISO week (Monday 09:00) shows the last full week against the average of the 4 weeks
// before it (the plan's kill rules compare against that average); a late or skipped 09:00 run still does (review P2);
// the later reports of the week show this week so far, but only once a saved report compared last week: a manual
// report or a failed run before it does not use the comparison up (review P3).
func TestScoreboardOnTheWeeksFirstReportComparesWithTheFourWeekAverage(t *testing.T) {
	monday := time.Date(2026, 12, 7, 9, 0, 0, 0, time.Local) // 2026-W50
	s := section(t, buildWith(t, board(), nil, "2026-W48", monday).Text)
	want := "## Scoreboard (last week 2026-W49; in brackets the average of 2026-W45 to 2026-W48)\n" +
		"  acme: checked 3 (2.0) · DONEs checked 50% (50%) · tok/checked 1.0M (2.0M) · ctx>100K 60% (25%) · asks 1 (0.0) · escapes 0 (0.0)\n" +
		"  bolt: checked 0 (0.0) · DONEs checked 0% (-) · tok/checked n/a (n/a) · ctx>100K n/a (n/a) · asks 0 (0.0) · escapes 0 (0.0)\n" +
		"  all teams: checked 3 (3.0) · DONEs checked 33% (46%) · tok/checked 1.0M (2.0M) · ctx>100K 96% (25%) · asks 1 (0.0) · escapes 0 (0.0)"
	if s != want {
		t.Fatalf("scoreboard:\n%s\nwant:\n%s", s, want)
	}
	for _, c := range []struct {
		compared string
		at       time.Time
		title    string
	}{
		{"2026-W49", monday.Add(9 * time.Hour), "## Scoreboard (2026-W50 so far;"},                                                    // Monday 18:00 after the 09:00 report
		{"2026-W48", monday.Add(9 * time.Hour), "## Scoreboard (last week 2026-W49;"},                                                 // only a manual report before it this week
		{"", monday.Add(4 * time.Hour), "## Scoreboard (last week 2026-W49;"},                                                         // the 09:00 run late
		{"", monday.Add(9 * time.Hour), "## Scoreboard (last week 2026-W49;"},                                                         // no report before
		{"2026-W52", monday.AddDate(0, 0, 28), "## Scoreboard (last week 2026-W53; in brackets the average of 2026-W49 to 2026-W52)"}, // 2027-01-04
	} {
		if s := section(t, buildWith(t, board(), nil, c.compared, c.at).Text); !strings.HasPrefix(s, c.title) {
			t.Errorf("compared %q, report %s: want %q in\n%s", c.compared, c.at, c.title, s)
		}
	}
}

// B8: a board that could not be read says why and makes the report partial; never a silent gap.
func TestScoreboardThatFailsMakesTheReportPartial(t *testing.T) {
	r := buildWith(t, nil, errors.New("bus: permission denied"), compared, wednesday)
	if s := section(t, r.Text); s != "## Scoreboard\n  n/a: bus: permission denied" || r.Status != "partial" ||
		!strings.Contains(r.Text, "! scoreboard not read: bus: permission denied\n") {
		t.Fatalf("status %s:\n%s", r.Status, r.Text)
	}
}

// B8: the scoreboard counts toward the 60 lines: with many leads and an overflowing board the report still fits, and
// the board keeps its lines (the goal and next lines go first).
func TestScoreboardKeepsTheReportInSixtyLines(t *testing.T) {
	dir := t.TempDir()
	in := input(nil, nil)
	for i := 0; i < 20; i++ {
		in.Leads = append(in.Leads, ingest.Lead{Name: fmt.Sprintf("p%02d:lead", i),
			StatusFile: statusFile(t, dir, fmt.Sprint(i, ".md"), block("2026-12-02 08:30", "nothing", "- [ ] one"))})
	}
	b := &score.Board{Active: map[string]bool{}, Missing: map[string]string{}}
	for i := 1; i <= 9; i++ {
		b.Active[fmt.Sprintf("2026-W49 t%d", i)] = true
	}
	in.Board = b
	r, err := Build(open(t), in, wednesday)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(r.Text, "\n"); n > 60 || !strings.Contains(r.Text, "  +3 more teams (full table: crius-score)\n  all teams:") {
		t.Fatalf("%d lines\n%s", n, r.Text)
	}
}

// B8 review P3: with no source of ticket passes at all (runs, tickets, transcripts), checked results and the checked
// share print n/a, not a count that only looks whole.
func TestScoreboardWithNoPassSourceSaysNAForChecks(t *testing.T) {
	b := board()
	for _, k := range []string{"runs", "tickets", "transcripts"} {
		b.Missing[k] = "no /h/" + k
	}
	s := section(t, buildWith(t, b, nil, compared, wednesday).Text)
	if !strings.Contains(s, "  acme: checked n/a (last wk n/a) · DONEs checked n/a · tok/checked 1.0M") ||
		!strings.Contains(s, "  all teams: checked n/a (last wk n/a) · DONEs checked n/a ·") {
		t.Fatalf("scoreboard:\n%s", s)
	}
	s = section(t, buildWith(t, b, nil, "", wednesday).Text)
	if !strings.Contains(s, "  acme: checked n/a (n/a) · DONEs checked n/a (n/a) · tok/checked") {
		t.Fatalf("scoreboard:\n%s", s)
	}
	delete(b.Missing, "runs") // one pass source read: the counts stand
	if s := section(t, buildWith(t, b, nil, compared, wednesday).Text); !strings.Contains(s, "  acme: checked 3 (last wk 5) · DONEs checked 50%") {
		t.Fatalf("scoreboard:\n%s", s)
	}
}
