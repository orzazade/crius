package digest

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/score"
)

// maxTeams bounds the scoreboard's team lines (the report keeps 60 lines); the rest are one "+N more" line.
const maxTeams = 6

// tally is one team's numbers, or every team's, over one or more ISO weeks.
type tally struct {
	checks, dones, checked, asks, escapes int
	tokens                                int64
	tokChecks                             int     // checked results in the team-weeks that have tokens
	hasTokens                             bool    // at least one team-week has tokens in record.db
	usd, aboveUSD                         float64 // list-price spend, and the part above score.CtxAbove context (B7)
}

func (t *tally) add(r score.Row, s *score.Spend) {
	if s != nil {
		t.usd += s.USD
		t.aboveUSD += s.AboveUSD
	}
	t.checks += r.Checks()
	t.dones += r.Dones
	t.checked += r.Checked
	t.asks += r.OwnerAsks
	t.escapes += r.Escapes
	if r.Tokens != nil {
		t.tokens += *r.Tokens
		t.tokChecks += r.Checks()
		t.hasTokens = true
	}
}

// scoreboard is the "## Scoreboard" section (B8, numbers from crius-score, package score): one line per team with a
// bus line this or last ISO week, most checked results first, at most maxTeams, then a total over every team.
// Columns: checked results, the share of DONE claims a check backs, tokens per checked result, the share of spend
// above 100K context (B7), owner asks, escapes.
// Until a saved report of this ISO week has compared last week (compared; cli reads it from the saved reports), a
// report shows last week against the average of the 4 weeks before it, as the plan's kill rules compare: the Monday
// 09:00 report, or the first after it when that run failed or was late; a manual report that did not compare does not
// use it up. The other reports show this week so far, last week's checked results in brackets. A source that does not
// exist prints n/a, never 0; the last line says why, and what the counts leave out. nil with no error: no board was
// built (a test of another section).
func scoreboard(b *score.Board, err error, compared string, now time.Time) []string {
	if err != nil {
		return []string{"", "## Scoreboard", "  n/a: " + err.Error()}
	}
	if b == nil {
		return nil
	}
	week := func(days int) string { return score.Week(now.AddDate(0, 0, days).Format("2006-01-02")) }
	cur, last := week(0), week(-7)
	weekly := compared != last
	shown, base := cur, []string{last}
	title := "## Scoreboard (" + cur + " so far; teams with bus lines this or last week)"
	if weekly {
		shown, base = last, []string{week(-35), week(-28), week(-21), week(-14)}
		title = "## Scoreboard (last week " + last + "; in brackets the average of " + base[0] + " to " + base[3] + ")"
	}
	out := []string{"", title}
	if na := b.Missing["bus"]; na != "" {
		return append(out, "  n/a: "+na)
	}
	inBase := map[string]bool{}
	for _, w := range base {
		inBase[w] = true
	}
	shownT, baseT := map[string]*tally{}, map[string]*tally{}
	var allShown, allBase tally
	at := func(m map[string]*tally, p string) *tally {
		if m[p] == nil {
			m[p] = &tally{}
		}
		return m[p]
	}
	for _, r := range b.Rows {
		switch {
		case r.Week == shown:
			s := b.BigContext[r.Week+" "+r.Project]
			at(shownT, r.Project).add(r, s)
			allShown.add(r, s)
		case inBase[r.Week]:
			s := b.BigContext[r.Week+" "+r.Project]
			at(baseT, r.Project).add(r, s)
			allBase.add(r, s)
		}
	}
	for k, s := range b.BigContext { // spend filed under no project counts in the all-teams share (review P3)
		switch w, p, _ := strings.Cut(k, " "); {
		case p != "":
		case w == shown:
			allShown.usd, allShown.aboveUSD = allShown.usd+s.USD, allShown.aboveUSD+s.AboveUSD
		case inBase[w]:
			allBase.usd, allBase.aboveUSD = allBase.usd+s.USD, allBase.aboveUSD+s.AboveUSD
		}
	}
	seen := map[string]bool{}
	var teams []string
	for k := range b.Active {
		w, p, _ := strings.Cut(k, " ")
		if (w == cur || w == last) && !seen[p] {
			seen[p] = true
			teams = append(teams, p)
		}
	}
	sort.Slice(teams, func(i, j int) bool {
		a, z := at(shownT, teams[i]), at(shownT, teams[j])
		if a.checks != z.checks {
			return a.checks > z.checks
		}
		if x, y := at(baseT, teams[i]).checks, at(baseT, teams[j]).checks; x != y {
			return x > y
		}
		if a.dones != z.dones {
			return a.dones > z.dones
		}
		return teams[i] < teams[j]
	})

	esc := b.Missing["escapes"] == ""
	// with no source of ticket passes at all the checked results are not counted whole: n/a (review P3)
	passRead := b.Missing["runs"] == "" || b.Missing["tickets"] == "" || b.Missing["transcripts"] == ""
	count := func(n int) string {
		if !passRead {
			return "n/a"
		}
		return fmt.Sprint(n)
	}
	avg := func(n int) string {
		if !passRead {
			return "n/a"
		}
		return fmt.Sprintf("%.1f", float64(n)/float64(len(base)))
	}
	share := func(t *tally) string {
		switch {
		case !passRead:
			return "n/a"
		case t.dones == 0:
			return "-"
		}
		return fmt.Sprintf("%.0f%%", float64(t.checked)*100/float64(t.dones))
	}
	perCheck := func(t *tally) string {
		switch {
		case b.TokensNA != "" || !t.hasTokens:
			return "n/a"
		case t.tokChecks == 0:
			return "-"
		}
		return score.Toks(t.tokens / int64(t.tokChecks))
	}
	// ctx is the share of list-price spend in requests above 100K context (B7), pooled; n/a with no priced request
	ctx := func(t *tally) string {
		if b.TokensNA != "" || b.BigContext == nil || t.usd <= 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.0f%%", t.aboveUSD*100/t.usd)
	}
	line := func(name string, s, z *tally) string {
		if !weekly {
			e := "n/a"
			if esc {
				e = fmt.Sprint(s.escapes)
			}
			return fmt.Sprintf("  %s: checked %s (last wk %s) · DONEs checked %s · tok/checked %s · ctx>100K %s · asks %d · escapes %s",
				name, count(s.checks), count(z.checks), share(s), perCheck(s), ctx(s), s.asks, e)
		}
		n := float64(len(base))
		e := "n/a"
		if esc {
			e = fmt.Sprintf("%d (%.1f)", s.escapes, float64(z.escapes)/n)
		}
		return fmt.Sprintf("  %s: checked %s (%s) · DONEs checked %s (%s) · tok/checked %s (%s) · ctx>100K %s (%s) · asks %d (%.1f) · escapes %s",
			name, count(s.checks), avg(z.checks), share(s), share(z), perCheck(s), perCheck(z), ctx(s), ctx(z), s.asks, float64(z.asks)/n, e)
	}
	for i, p := range teams {
		if i == maxTeams {
			out = append(out, fmt.Sprintf("  +%d more teams (full table: crius-score)", len(teams)-maxTeams))
			break
		}
		out = append(out, line(p, at(shownT, p), at(baseT, p)))
	}
	out = append(out, line("all teams", &allShown, &allBase))

	var na []string
	if b.TokensNA != "" {
		na = append(na, "tokens "+b.TokensNA)
	}
	if !esc {
		na = append(na, "escapes n/a: "+b.Missing["escapes"])
	}
	if q := b.Missing["queue"]; q != "" {
		na = append(na, "owner asks count bus lines only: "+q)
	}
	var noPass []string
	for _, k := range []string{"runs", "tickets", "transcripts"} {
		if m := b.Missing[k]; m != "" {
			noPass = append(noPass, m)
		}
	}
	if len(noPass) > 0 {
		na = append(na, "ticket passes n/a: "+strings.Join(noPass, ", "))
	}
	if na = append(na, b.Partial...); len(na) > 0 {
		out = append(out, "  gaps: "+strings.Join(na, " · "))
	}
	return out
}
