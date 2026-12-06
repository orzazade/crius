package ingest

// Items and their verdicts from the bus (docs/RULES.md §1.3-1.4, store/verdicts.go). A DONE whose `evidence:` file
// passes the DONE gate files an item for the evidence's item word in the sender's project, built by the sender, with the
// gate its optional `kind:` names (merge or small, default small). After the bus is read, every VERIFIED (a pass) or FAIL
// (a fail) at or after an item's DONE, from an independent checker other than its builder, that names the item's word,
// its id or its sha files a verdict; the store accepts the item once its gate's rule holds. A checker's line is in the
// item's project: a qa role's own project, or for crius:lead the projects it is sent to. Both are keyed by the bus line,
// so a re-read files nothing twice.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/orzazade/crius/internal/evidence"
	"github.com/orzazade/crius/internal/store"
)

// fileDone files the item a DONE line's evidence names, in the line's transaction. text is the line's whole text (the
// stored one is cut): the evidence path may come late in a long line. Evidence that cannot be read or is not valid
// opens no item and is a warning (the run is not partial: the line is read).
func (r *runner) fileDone(tx *sql.Tx, key string, e event, text string) error {
	p := evidence.Path(text)
	if p == "" {
		return nil
	}
	var filed int // a re-read DONE is filed already; its evidence file may be gone since
	if err := tx.QueryRow("select count(*) from item_done where source = ?", key).Scan(&filed); err != nil || filed > 0 {
		return err
	}
	got, _, err := evidence.Read(p)
	if err == nil {
		if problem := evidence.Problem(p, got); problem != "" {
			err = errors.New(problem)
		}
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
	r.warn(false, "DONE from %s:%s at %s names evidence that opens no item: %v", e.project, e.actor, e.ts, err)
	return nil
}

var shaWord = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)

type openItem struct {
	id, project, word, sha, builder, opened string
	re                                      *regexp.Regexp
}

// names says whether a checker's text names the item: its word or id as a whole word, or a sha of 7+ hex on its sha.
func (it openItem) names(text string, shas []string) bool {
	if it.re.MatchString(text) {
		return true
	}
	for _, s := range append(shaWord.FindAllString(text, -1), shas...) {
		// a sha, not a number: it has a letter (as store.bind reads a line)
		if strings.ContainsAny(s, "abcdef") && (strings.HasPrefix(it.sha, s) || strings.HasPrefix(s, it.sha)) {
			return true
		}
	}
	return false
}

// bindVerdicts files the verdicts of every VERIFIED and FAIL line on or after the oldest filed item's DONE.
func (r *runner) bindVerdicts() {
	if err := r.inTx(func(tx *sql.Tx) error {
		items, err := filedItems(tx)
		if err != nil || len(items) == 0 {
			return err
		}
		byProject := map[string][]openItem{}
		oldest := items[0].opened
		for _, it := range items {
			byProject[it.project] = append(byProject[it.project], it)
			oldest = min(oldest, it.opened)
		}
		rows, err := tx.Query("select id, ts, kind, coalesce(project, ''), coalesce(actor, ''), coalesce(refs, ''),"+
			" coalesce(text, '') from event where kind in ('verified', 'fail') and ts >= ? order by ts, id", oldest)
		if err != nil {
			return err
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
				return err
			}
			lines = append(lines, l)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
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
					return fmt.Errorf("event:%d has bad refs: %w", l.id, err)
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
					if seen[it.id] || l.ts < it.opened || sender == it.builder || !it.names(l.tx, refs["sha"]) {
						continue
					}
					seen[it.id] = true
					accepted, err := store.FileVerdict(ctx, tx, store.VerdictInput{Item: it.id, Checker: sender,
						Pass: l.kind == "verified", Ref: fmt.Sprint("event:", l.id), TS: l.ts})
					if err != nil {
						return err
					}
					if accepted {
						r.st.ItemsAccepted++
					}
				}
			}
		}
		return nil
	}); err != nil {
		r.warn(true, "binding verdicts to items: %v", err)
	}
}

// filedItems reads every item filed from a DONE, with the time of its first DONE.
func filedItems(tx *sql.Tx) ([]openItem, error) {
	rows, err := tx.Query("select i.id, i.project, i.evidence_item, i.sha, i.builder, min(d.ts) from item i" +
		" join item_done d on d.item = i.id where i.builder is not null group by i.id order by i.id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openItem
	for rows.Next() {
		var it openItem
		if err := rows.Scan(&it.id, &it.project, &it.word, &it.sha, &it.builder, &it.opened); err != nil {
			return nil, err
		}
		it.re = regexp.MustCompile(`(?:^|[^A-Za-z0-9#-])(?:` + regexp.QuoteMeta(it.word) + `|` + regexp.QuoteMeta(it.id) +
			`)(?:[^A-Za-z0-9#-]|$)`)
		out = append(out, it)
	}
	return out, rows.Err()
}
