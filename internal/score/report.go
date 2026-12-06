package score

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/orzazade/crius/internal/ingest"
	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/store"
)

// Options: Weeks is how many of the newest ISO weeks the tables show (0: all); the totals always cover every week.
type Options struct {
	Weeks int
	JSON  bool
}

// statusNote says why owner status questions are not counted: no store keeps the owner's own words.
const statusNote = "n/a: no source (record.db prompt events keep no text; OWNER bus lines are Crius relaying the owner, not his questions)"

// Totals are every week together.
type Totals struct {
	Checks       int            `json:"checks"`
	Kinds        map[string]int `json:"kinds"`
	Self         int            `json:"self_checks_left_out"`
	Skipped      int            `json:"bus_lines_not_read"`
	Dones        int            `json:"dones"`
	CheckedDones int            `json:"checked_dones"`
	Share        float64        `json:"checked_share_pct"`
	OwnerAsks    int            `json:"owner_asks"`
	Escapes      int            `json:"escapes"`
	// Missing is source -> "no <path>" for a source that does not exist: its counts are n/a, not 0
	Missing       map[string]string `json:"missing_sources,omitempty"`
	Vanished      int               `json:"files_gone_while_read"`
	BadEscapeRows int               `json:"escape_rows_with_bad_date"`
}

// WeekQuota is the Max quota used in an ISO week: each login's highest seven-day % per reset, spread evenly over the
// seven days before the reset (100 = one account-week).
type WeekQuota struct {
	Week   string  `json:"week"`
	Pct    float64 `json:"quota_pct"`
	Checks int     `json:"checks"`
}

type output struct {
	Totals      Totals      `json:"totals"`
	Rows        []Row       `json:"rows"`
	Quota       []WeekQuota `json:"quota_per_week,omitempty"`
	TokensNote  string      `json:"tokens_note"`
	LongCtxNote string      `json:"long_ctx_note"`
	QuotaNote   string      `json:"quota_note"`
	StatusNote  string      `json:"owner_status_questions"`
	Unprojected int64       `json:"tokens_with_no_project"`
}

// Report counts home and writes the scorecard as text or JSON.
func Report(home string, o Options, w io.Writer) error {
	r, err := Count(home)
	if err != nil {
		return err
	}
	rows := Rows(r)
	out := output{Totals: totals(r), StatusNote: statusNote}

	db, note := openRecord(home)
	if db == nil {
		out.TokensNote, out.QuotaNote, out.LongCtxNote = note, note, note
	} else {
		defer db.Close()
		out.TokensNote = "input + output + cache read + cache write tokens, by the project the quota report files each session under"
		rows, out.Unprojected, err = addTokens(home, db, rows)
		if err != nil {
			out.TokensNote = "n/a: " + err.Error()
			out.LongCtxNote = out.TokensNote
		} else {
			out.LongCtxNote = fmt.Sprintf("%% of each row's list-price $ in requests whose context (input + cache read + cache write)"+
				" is above %dK; n/a when the row has no priced request; * some requests had no list price and are left out", CtxAbove/1000) + note
			n := 0
			for _, w := range rows {
				if w.Tokens == nil && (w.Dones > 0 || w.Checks() > 0) {
					n++
				}
			}
			out.TokensNote += fmt.Sprintf("; n/a in %d team-weeks with bus lines but no request of that project in record.db"+
				" (sessions not ingested, or filed under no project)", n) + note
		}
		out.QuotaNote = "per week only, every Max login (100 = one account-week); per team n/a: quota is measured per login, not per team;" +
			" a running quota period is spread over all 7 of its days, so the current week reads low" + note
		out.Quota, err = weekQuota(db, rows)
		if err != nil {
			out.QuotaNote, out.Quota = "n/a: "+err.Error(), nil
		} else if len(out.Quota) == 0 {
			out.QuotaNote = "n/a: record.db has no Max seven-day sample"
		}
	}
	out.Rows = newest(rows, o.Weeks)
	if o.JSON {
		e := json.NewEncoder(w)
		e.SetIndent("", "  ")
		return e.Encode(out)
	}
	return text(w, out, db != nil)
}

func totals(r *Result) Totals {
	t := Totals{Kinds: map[string]int{}, Self: r.Self, Skipped: r.Skipped, OwnerAsks: len(r.Asks), Escapes: len(r.Escapes),
		Missing: r.Missing, Vanished: r.Vanished, BadEscapeRows: r.BadEscapes}
	for _, c := range r.Checks {
		t.Checks++
		t.Kinds[c.Kind]++
	}
	for _, d := range r.Dones {
		t.Dones++
		if d.Checked {
			t.CheckedDones++
		}
	}
	if t.Dones > 0 {
		t.Share = float64(t.CheckedDones) * 100 / float64(t.Dones)
	}
	return t
}

// openRecord opens record.db read only, or gives why it cannot. mode=ro sees the writes still in the -wal file; it
// fails with no -shm file (an idle store), and then immutable=1 reads the main file alone, which the note says.
func openRecord(home string) (db *sql.DB, note string) {
	path := filepath.Join(home, "state", "record.db")
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, "n/a: no record.db at " + path
		}
		return nil, "n/a: " + err.Error()
	}
	if db, err := openAs(path, "mode=ro"); err == nil {
		return db, ""
	}
	db, err := openAs(path, "immutable=1")
	if err != nil {
		return nil, "n/a: " + err.Error()
	}
	return db, " (record.db read without its -wal file: writes not yet checkpointed are left out)"
}

func openAs(path, query string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", store.URI(path, query))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("select count(*) from quota"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// CtxAbove is the context (fresh input + cache read + cache write) above which a request's spend is long-context
// spend (B7, small fresh sessions: about 80% of recorded spend was above it on 12-06; the target is under 40%).
const CtxAbove = 100000

// Spend is one project's requests in one ISO week (local time): their tokens, the list price of the priced ones, the
// part of it in requests whose context is above CtxAbove, and how many had no list price.
type Spend struct {
	Tokens        int64
	USD, AboveUSD float64
	Unpriced      int
}

// Share is AboveUSD as a % of USD; false (n/a) when no request was priced.
func (s Spend) Share() (float64, bool) {
	if s.USD <= 0 {
		return 0, false
	}
	return s.AboveUSD * 100 / s.USD, true
}

// SpendByWeek reads every request of record.db once, by "<ISO week> <project>" as the quota report files it; requests
// with no project are under "<ISO week> " (an empty project). The digest and crius-score read the long-context share
// from here.
func SpendByWeek(home string, db *sql.DB) (map[string]*Spend, error) {
	p, err := ingest.QuotaProjects(home)
	if err != nil {
		return nil, err
	}
	m := map[string]*Spend{}
	err = quota.Requests(db, p, func(r quota.Request) {
		k := Week(r.At.Local().Format("2006-01-02")) + " " + r.Project
		if m[k] == nil {
			m[k] = &Spend{}
		}
		s := m[k]
		s.Tokens += r.Tokens
		switch {
		case r.USD == nil:
			s.Unpriced++
		case r.Ctx > CtxAbove:
			s.USD += *r.USD
			s.AboveUSD += *r.USD
		default:
			s.USD += *r.USD
		}
	})
	if err != nil {
		return nil, err
	}
	return m, nil
}

// addTokens adds each request's tokens, and the long-context share of its spend, to its project's row of the request's
// ISO week (local time), adding rows for projects with spend and no bus line that week. Requests with no project are
// summed apart.
func addTokens(home string, db *sql.DB, rows []Row) ([]Row, int64, error) {
	spend, err := SpendByWeek(home, db)
	if err != nil {
		return rows, 0, err
	}
	rows, none := fillTokens(rows, spend)
	return rows, none, nil
}

// fillTokens is addTokens on spend already read.
func fillTokens(rows []Row, spend map[string]*Spend) ([]Row, int64) {
	m := map[string]*Row{}
	for i := range rows {
		m[rows[i].Week+" "+rows[i].Project] = &rows[i]
	}
	var none int64
	for k, s := range spend {
		wk, project, _ := strings.Cut(k, " ")
		if project == "" {
			none += s.Tokens
			continue
		}
		if m[k] == nil {
			m[k] = &Row{Week: wk, Project: project, Kinds: map[string]int{}}
		}
		m[k].Tokens = &s.Tokens
		if v, ok := s.Share(); ok {
			m[k].LongCtx = &v
		}
		m[k].Unpriced = s.Unpriced
	}
	return sorted(m), none
}

func weekQuota(db *sql.DB, rows []Row) ([]WeekQuota, error) {
	q, err := db.Query("select login, epoch, max(seven_day_pct) from quota where account = 'max' and login <> ''" +
		" and epoch is not null and seven_day_pct is not null group by login, epoch")
	if err != nil {
		return nil, err
	}
	defer q.Close()
	// a window's reset can be sampled a few seconds apart; to the hour it is one window (review P2-4)
	type window struct {
		login string
		epoch int64
	}
	most := map[window]float64{}
	for q.Next() {
		var w window
		var used float64
		if err := q.Scan(&w.login, &w.epoch, &used); err != nil {
			return nil, err
		}
		w.epoch = (w.epoch + 1800) / 3600 * 3600
		most[w] = max(most[w], used)
	}
	if err := q.Err(); err != nil {
		return nil, err
	}
	pct := map[string]float64{}
	for w, used := range most {
		start := time.Unix(w.epoch, 0).Add(-7 * 24 * time.Hour)
		for k := range 7 {
			pct[Week(start.AddDate(0, 0, k).Format("2006-01-02"))] += used / 7
		}
	}
	checks := map[string]int{}
	for _, w := range rows {
		checks[w.Week] += w.Checks()
	}
	out := make([]WeekQuota, 0, len(pct))
	for wk, v := range pct {
		out = append(out, WeekQuota{wk, v, checks[wk]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Week < out[j].Week })
	return out, nil
}

// newest keeps the rows of the newest n weeks (0: all).
func newest(rows []Row, n int) []Row {
	if n <= 0 {
		return rows
	}
	var weeks []string
	for _, w := range rows {
		if len(weeks) == 0 || weeks[len(weeks)-1] != w.Week {
			weeks = append(weeks, w.Week)
		}
	}
	if len(weeks) <= n {
		return rows
	}
	from := weeks[len(weeks)-n]
	for i, w := range rows {
		if w.Week >= from {
			return rows[i:]
		}
	}
	return nil
}

func pct(a, b int) string {
	if b == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", float64(a)*100/float64(b))
}

// Toks is a token count short: 950, 12k, 3.4M, 1.25G.
func Toks(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.2fG", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func text(w io.Writer, o output, haveDB bool) error {
	t := o.Totals
	var kinds []string
	for _, k := range []string{"crius", "team-qa", "ticket", "gate"} {
		kinds = append(kinds, fmt.Sprintf("%s %d", k, t.Kinds[k]))
	}
	if na := t.Missing["bus"]; na != "" {
		fmt.Fprintf(w, "checked results (all weeks): n/a: %s\n", na)
		fmt.Fprintf(w, "DONE claims: n/a: %s\n", na)
	} else {
		fmt.Fprintf(w, "checked results (all weeks): %d (%s); self checks left out: %d\n", t.Checks, strings.Join(kinds, ", "), t.Self)
		fmt.Fprintf(w, "DONE claims: %d, checked %d (%s)\n", t.Dones, t.CheckedDones, pct(t.CheckedDones, t.Dones))
	}
	asks, esc := fmt.Sprint(t.OwnerAsks), fmt.Sprint(t.Escapes)
	if t.Missing["bus"] != "" && t.Missing["queue"] != "" {
		asks = "n/a: " + t.Missing["bus"] + ", " + t.Missing["queue"]
	}
	if na := t.Missing["escapes"]; na != "" {
		esc = "n/a: " + na
	}
	fmt.Fprintf(w, "owner asks: %s; escapes: %s\n", asks, esc)
	if na := t.Missing["runs"]; na != "" {
		fmt.Fprintf(w, "run logs: n/a: %s (ticket passes there not read)\n", na)
	}
	for _, src := range []struct{ key, label string }{{"tickets", "ticket files"}, {"transcripts", "transcripts"}} {
		if na := t.Missing[src.key]; na != "" {
			fmt.Fprintf(w, "%s: n/a: %s (ticket passes there not read)\n", src.label, na)
		}
	}
	if t.Vanished > 0 {
		fmt.Fprintf(w, "files gone while read, skipped: %d\n", t.Vanished)
	}
	if t.BadEscapeRows > 0 {
		fmt.Fprintf(w, "escapes.tsv rows with a bad date, not counted: %d\n", t.BadEscapeRows)
	}
	fmt.Fprintf(w, "bus lines dated but not in the bus grammar, not read: %d\n", t.Skipped)
	fmt.Fprintf(w, "tokens: %s\n", o.TokensNote)
	if o.Unprojected > 0 {
		fmt.Fprintf(w, "tokens with no project (not in any row): %s\n", Toks(o.Unprojected))
	}
	fmt.Fprintf(w, "ctx>100K$: %s\n", o.LongCtxNote)
	fmt.Fprintf(w, "quota: %s\n", o.QuotaNote)
	fmt.Fprintf(w, "status questions: %s\n", o.StatusNote)

	tokensOK := haveDB && !strings.HasPrefix(o.TokensNote, "n/a")
	qw := map[string]WeekQuota{}
	for _, q := range o.Quota {
		qw[q.Week] = q
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	week := ""
	for _, r := range o.Rows {
		if r.Week != week {
			week = r.Week
			tw.Flush()
			fmt.Fprintf(w, "\n== %s", week)
			if q, ok := qw[week]; ok {
				per := "-"
				if q.Checks > 0 {
					per = fmt.Sprintf("%.2f%%", q.Pct/float64(q.Checks))
				}
				fmt.Fprintf(w, "  quota %.0f%%, per checked result %s", q.Pct, per)
			}
			fmt.Fprintln(w)
			fmt.Fprintln(tw, "project\tdone\tchecked\tshare\tchecks\tcrius\tteam-qa\tticket\tgate\ttokens\ttok/check\tasks\tescapes\tctx>100K$\t")
		}
		tk, per, long := "n/a", "n/a", "n/a"
		if tokensOK && r.Tokens != nil {
			tk, per = Toks(*r.Tokens), "-"
			if r.LongCtx != nil {
				long = fmt.Sprintf("%.1f%%", *r.LongCtx)
				if r.Unpriced > 0 {
					long += "*"
				}
			}
			if c := r.Checks(); c > 0 {
				per = Toks(*r.Tokens / int64(c))
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%s\t%d\t%d\t%d\t%d\t%d\t%s\t%s\t%d\t%d\t%s\t\n", r.Project, r.Dones, r.Checked,
			pct(r.Checked, r.Dones), r.Checks(), r.Kinds["crius"], r.Kinds["team-qa"], r.Kinds["ticket"], r.Kinds["gate"],
			tk, per, r.OwnerAsks, r.Escapes, long)
	}
	return tw.Flush()
}
