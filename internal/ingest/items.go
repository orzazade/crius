package ingest

// Items and their verdicts from the bus (docs/RULES.md §1.3-1.4, store/verdicts.go). A DONE at or after itemsSince
// whose `evidence:` file passes the DONE gate, and was written by the time of the DONE, files an item for the
// evidence's item word in the sender's project, built by the sender, with the gate its optional `kind:` names (merge or
// small, default small). After the bus is read, every new VERIFIED (a pass) or FAIL (a fail) at or after an open item's
// newest DONE, from an independent checker (store.Independent) other than its builder, that names the item's word, its
// id or its sha files a verdict; the store accepts the item once its gate's rule holds. A checker's line is in the
// item's project: a qa role's own project, or for crius:lead the projects it is sent to. Both are keyed by the bus line,
// so a re-read files nothing twice; the verdict scan keeps the newest event id it read (coverage verdicts/event).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/evidence"
	"github.com/orzazade/crius/internal/store"
)

// itemsSince is when items start: no DONE before it files one (no back-fill of the bus before the done gate, owner
// 12-07). Local time, as bus stamps are.
var itemsSince = time.Date(2026, 12, 7, 0, 0, 0, 0, time.Local)

// evidenceSlack is how long after its DONE an evidence file may still be written; a later one was rewritten.
const evidenceSlack = 10 * time.Minute

// noteMax is how many examples one run's summary warning names.
const noteMax = 3

// itemNotes are the things items.go skipped in a run, one summary warning each (warnItems): never one per line.
type itemNotes struct{ noItem, late, badRefs []string }

func note(list *[]string, s string) { *list = append(*list, s) }

// fileDone files the item a DONE line's evidence names, in the line's transaction. text is the line's whole text (the
// stored one is cut): the evidence path may come late in a long line. Evidence that cannot be read, is not valid or
// was written after the DONE opens no item and is noted (the run is not partial: the line is read).
func (r *runner) fileDone(tx *sql.Tx, key string, e event, text string) error {
	p := evidence.Path(text)
	if p == "" {
		return nil
	}
	done, err := time.Parse("2006-01-02T15:04:05Z", e.ts)
	if err != nil {
		return err
	}
	if done.Before(itemsSince) {
		return nil
	}
	var filed int // a re-read DONE is filed already; its evidence file may be gone since
	if err := tx.QueryRow("select count(*) from item_done where source = ?", key).Scan(&filed); err != nil || filed > 0 {
		return err
	}
	where := fmt.Sprintf("%s:%s at %s", e.project, e.actor, e.ts)
	got, mtime, err := evidence.Read(p)
	if err == nil {
		if problem := evidence.Problem(p, got); problem != "" {
			err = errors.New(problem)
		}
	}
	if err == nil && mtime.After(done.Add(evidenceSlack)) {
		r.st.DoneNoItem++
		note(&r.items.late, where)
		return nil
	}
	if err == nil {
		gate := got["kind"]
		if gate == "" {
			gate = store.GateSmall
		}
		_, err = store.FileDone(context.Background(), tx, store.DoneInput{Source: key, Project: e.project,
			Builder: e.project + ":" + e.actor, Item: r.text(got["item"]), Sha: got["sha"], Gate: gate,
			Criteria: r.text(fmt.Sprintf("%s passes on %s (%s)", got["test"], got["sha"], got["counts"])), TS: e.ts})
		if err == nil {
			r.st.DoneFiled++
			return nil
		}
		if !store.IsRefused(err) {
			return err
		}
	}
	r.st.DoneNoItem++
	note(&r.items.noItem, fmt.Sprintf("%s (%v)", where, err))
	return nil
}

// warnItems gives each kind of skip one warning for the run: how many, and the first few.
func (r *runner) warnItems() {
	for _, n := range []struct {
		list []string
		what string
	}{
		{r.items.noItem, "DONE lines name evidence that opens no item"},
		{r.items.late, fmt.Sprintf("DONE lines name evidence written more than %d min after the DONE (rewritten "+
			"later); no item opened", int(evidenceSlack.Minutes()))},
		{r.items.badRefs, "VERIFIED or FAIL lines have refs that are no JSON; skipped as verdicts"},
	} {
		if len(n.list) == 0 {
			continue
		}
		first := n.list[:min(len(n.list), noteMax)]
		r.warn(false, "%d %s; first: %s", len(n.list), n.what, strings.Join(first, "; "))
	}
}

// shaWord is a sha in a checker's text as store.bind reads one: 7-40 hex with a letter and a digit (not "acceded").
var shaWord = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

func isSha(s string) bool {
	return strings.ContainsAny(s, "abcdef") && strings.ContainsAny(s, "0123456789")
}

type openItem struct {
	id, project, word, sha, builder, since string // since: the newest DONE's time
	re                                     *regexp.Regexp
}

// names says whether a checker's text names the item: its word or id whole, or a sha on its sha. "." and "/" do not
// end a word unless a space or the end follows the "." ("M3.1" and "M3/x" are other ids; "checked M3." is M3).
func (it openItem) names(text string, shas []string) bool {
	if it.re.MatchString(text) {
		return true
	}
	for _, s := range append(shaWord.FindAllString(text, -1), shas...) {
		if isSha(s) && (strings.HasPrefix(it.sha, s) || strings.HasPrefix(s, it.sha)) {
			return true
		}
	}
	return false
}

// bindVerdicts files the verdicts of the VERIFIED and FAIL lines read since the last scan, on the open items filed
// from a DONE. A line whose refs are no JSON is skipped and noted, never a failed run.
func (r *runner) bindVerdicts() {
	defer r.warnItems()
	if err := r.inTx(func(tx *sql.Tx) error {
		c, err := getCursor(tx, "verdicts", "event")
		if err != nil {
			return err
		}
		var top int64
		if err := tx.QueryRow("select coalesce(max(id), 0) from event").Scan(&top); err != nil {
			return err
		}
		if top <= c.offset {
			return nil
		}
		items, err := openItems(tx)
		if err != nil {
			return err
		}
		n := 0
		if len(items) > 0 {
			if n, err = r.scanVerdicts(tx, items, c.offset, top); err != nil {
				return err
			}
		}
		c.offset = top
		return saveCursor(tx, "verdicts", "event", c, n)
	}); err != nil {
		r.warn(true, "binding verdicts to items: %v", err)
	}
}

// scanVerdicts files the verdicts in the events after the high-water id from, up to top, and gives how many it read.
func (r *runner) scanVerdicts(tx *sql.Tx, items []openItem, from, top int64) (int, error) {
	byProject := map[string][]openItem{}
	oldest := items[0].since
	for _, it := range items {
		byProject[it.project] = append(byProject[it.project], it)
		oldest = min(oldest, it.since)
	}
	rows, err := tx.Query("select id, ts, kind, coalesce(project, ''), coalesce(actor, ''), coalesce(refs, ''),"+
		" coalesce(text, '') from event where kind in ('verified', 'fail') and ts >= ? and id > ? and id <= ?"+
		" order by ts, id", oldest, from, top)
	if err != nil {
		return 0, err
	}
	type line struct {
		id                                 int64
		ts, kind, project, actor, refs, tx string
	}
	var lines []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.ts, &l.kind, &l.project, &l.actor, &l.refs, &l.tx); err != nil {
			rows.Close()
			return 0, err
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	ctx := context.Background()
	for _, l := range lines {
		sender := l.project + ":" + l.actor
		if !store.Independent(sender) {
			continue
		}
		var refs map[string][]string
		if l.refs != "" {
			if err := json.Unmarshal([]byte(l.refs), &refs); err != nil {
				note(&r.items.badRefs, fmt.Sprintf("event:%d (%v)", l.id, err))
				continue
			}
		}
		projects := []string{l.project}
		if sender == "crius:lead" {
			projects = nil
			for _, to := range refs["to"] {
				p, _, _ := strings.Cut(to, ":")
				projects = append(projects, p)
			}
		}
		seen := map[string]bool{}
		for _, p := range projects {
			for _, it := range byProject[p] {
				if seen[it.id] || l.ts < it.since || sender == it.builder || !it.names(l.tx, refs["sha"]) {
					continue
				}
				seen[it.id] = true
				accepted, err := store.FileVerdict(ctx, tx, store.VerdictInput{Item: it.id, Checker: sender,
					Pass: l.kind == "verified", Ref: fmt.Sprint("event:", l.id), TS: l.ts})
				if err != nil {
					return 0, err
				}
				if accepted {
					r.st.ItemsAccepted++
				}
			}
		}
	}
	return len(lines), nil
}

// openItems reads the open items filed from a DONE, each with its newest DONE's time.
func openItems(tx *sql.Tx) ([]openItem, error) {
	rows, err := tx.Query("select i.id, i.project, i.evidence_item, i.sha, i.builder, max(d.ts) from item i" +
		" join item_done d on d.item = i.id where i.builder is not null and i.state = 'open' group by i.id order by i.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openItem
	for rows.Next() {
		var it openItem
		if err := rows.Scan(&it.id, &it.project, &it.word, &it.sha, &it.builder, &it.since); err != nil {
			return nil, err
		}
		// RE2 has no look-around: the edges are groups. A word char, '#', '-', '+', '_', '/' or a '.' before a word
		// character joins the word.
		it.re = regexp.MustCompile(`(?:^|[^A-Za-z0-9#+_./-])(?:` + regexp.QuoteMeta(it.word) + `|` +
			regexp.QuoteMeta(it.id) + `)(?:[^A-Za-z0-9#+_./-]|\.(?:[^A-Za-z0-9]|$)|$)`)
		out = append(out, it)
	}
	return out, rows.Err()
}
