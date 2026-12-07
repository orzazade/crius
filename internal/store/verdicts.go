package store

// Items filed from a DONE's evidence, and the independent verdicts that close them (docs/RULES.md §1.3-1.4).
// crius-ingest files a DONE whose `evidence:` file passes the gate as an item (FileDone), and each later VERIFIED
// (pass) or FAIL (fail) from an independent checker that names it as a verdict (FileVerdict). An independent checker is
// crius:lead or a role qa or qa-… (Independent), never the item's builder (the DONE's sender). The newest verdict per
// checker since the item's newest DONE counts. A small item is accepted on one pass with more passes than fails; a merge item needs three distinct
// checkers and more passes than fails (2 of 3 at least). Every close goes through mayClose, the hand-run
// `record accept` too: an item is never accepted on its builder's own word.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// execer is a *sql.Tx, a *sql.Conn or a *sql.DB; the caller owns the transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Gates: how many independent checkers an item needs.
const (
	GateSmall = "small" // one pass
	GateMerge = "merge" // three distinct checkers, more passes than fails
)

// MergeCheckers is how many distinct checkers a merge item needs.
const MergeCheckers = 3

// DoneInput is one DONE line with valid evidence. Source is its event source_key; Item is the evidence `item` value
// (its first word names the item); Criteria is the one criterion the evidence states.
type DoneInput struct{ Source, Project, Builder, Item, Sha, Gate, Criteria, TS string }

type VerdictInput struct {
	Item, Checker string
	Pass          bool
	Ref, TS       string // Ref: the bus line, event:<n>
}

// Verdict is a checker's newest verdict on an item.
type Verdict struct {
	Checker string
	Pass    bool
	Ref, TS string
}

// Tally is an item's verdicts as they count: the newest per checker.
type Tally struct {
	Gate, Builder, Sha      string
	Checkers, Passes, Fails int
	Need                    int  // distinct checkers the gate needs
	Met                     bool // the gate's rule holds
	Verdicts                []Verdict
}

// Independent is the one rule for an independent check (RULES §3.4), for crius-score and for item verdicts alike: the
// sender is crius:lead, or its role is qa, qa<digits> (separate QA agents on one team: qa1, qa2) or starts with qa-.
// A bare role is its own role. Independence is by role name: a bus line carries no session.
func Independent(sender string) bool {
	if sender == "crius:lead" {
		return true
	}
	role := sender
	if _, r, ok := strings.Cut(sender, ":"); ok {
		role = r
	}
	return IsQARole(role)
}

// IsQARole: qa, qa<digits> or qa-<anything>; not qaboss or squad.
func IsQARole(role string) bool {
	if role == "qa" || strings.HasPrefix(role, "qa-") {
		return true
	}
	digits := strings.TrimPrefix(role, "qa")
	if digits == role || digits == "" {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

var wordTrim = "()[]{}.,;:'\"`"

// ItemWord is the word an evidence `item` value names its item by: its first word with an id's shape, an upper-case
// letter first and a digit in it (M3, F-118, B1+B3, AB-7; RULES §3.1), without punctuation around it; "" when it has
// none. A lower-case word (v2, env020, k8s) or the project's name would match lines about other things.
func ItemWord(item string) string {
	for _, f := range strings.Fields(item) {
		if f = strings.Trim(f, wordTrim); itemWordRe.MatchString(f) && strings.ContainsAny(f, "0123456789") {
			return f
		}
	}
	return ""
}

var itemWordRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9._#+-]*$`)

// FileDone files the item a DONE names, once per DONE line: a DONE for an evidence item word with no open item of that
// word in the project opens a new one; a DONE for the open one moves it to the newer sha, and only verdicts at or after
// that DONE count (ItemTally).
func FileDone(ctx context.Context, q execer, in DoneInput) (string, error) {
	word := ItemWord(in.Item)
	switch {
	case !Slug.MatchString(in.Project):
		return "", refused("bad project slug %q", in.Project)
	case word == "":
		return "", refused("evidence item %q has no id-shaped word (an upper-case letter first and a digit, like M3 or"+
			" F-118) to name it", in.Item)
	case !hexRe.MatchString(in.Sha):
		return "", refused("sha %q is no git sha", in.Sha)
	case in.Gate != GateSmall && in.Gate != GateMerge:
		return "", refused("kind must be %s or %s, got %q", GateMerge, GateSmall, in.Gate)
	case !nameRe.MatchString(in.Builder) || !strings.Contains(in.Builder, ":"):
		return "", refused("builder %q is no project:role", in.Builder)
	}
	var id string
	switch err := q.QueryRowContext(ctx, "select item from item_done where source = ?", in.Source).Scan(&id); err {
	case nil:
		return id, nil // this DONE is filed
	case sql.ErrNoRows:
	default:
		return "", err
	}
	err := q.QueryRowContext(ctx, "select id from item where project = ? and evidence_item = ? and state = 'open'"+
		" order by n desc limit 1", in.Project, word).Scan(&id)
	switch {
	case err == sql.ErrNoRows:
		crit, err := criteriaJSON([]string{in.Criteria})
		if err != nil {
			return "", err
		}
		var n int
		if err := q.QueryRowContext(ctx, "select coalesce(max(n), 0) + 1 from item where project = ?",
			in.Project).Scan(&n); err != nil {
			return "", err
		}
		id = fmt.Sprintf("%s#%d", in.Project, n)
		if _, err := q.ExecContext(ctx, "insert into item (id, project, n, kind, title, criteria, opened, evidence_item,"+
			" sha, builder, gate) values (?,?,?,'code',?,?,?,?,?,?,?)", id, in.Project, n, truncate(in.Item, MaxLen),
			string(crit), in.TS, word, in.Sha, in.Builder, in.Gate); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	default:
		// the newer DONE's sha; the first builder and gate stay (a second sender does not make the first independent)
		if _, err := q.ExecContext(ctx, "update item set sha = ? where id = ?", in.Sha, id); err != nil {
			return "", err
		}
	}
	_, err = q.ExecContext(ctx, "insert into item_done (source, item, sha, ts) values (?,?,?,?)", in.Source, id, in.Sha,
		in.TS)
	return id, err
}

// FileVerdict files a checker's verdict on an item once per bus line, and accepts the item when its gate's rule holds.
// It returns whether this call accepted the item. A verdict from the builder or a non-independent sender is refused.
func FileVerdict(ctx context.Context, q execer, in VerdictInput) (bool, error) {
	if !eventRe.MatchString(in.Ref) {
		return false, refused("a verdict's ref is event:<n>, got %q", in.Ref)
	}
	var builder sql.NullString
	switch err := q.QueryRowContext(ctx, "select builder from item where id = ?", in.Item).Scan(&builder); err {
	case nil:
	case sql.ErrNoRows:
		return false, refused("%s is not a known item", in.Item)
	default:
		return false, err
	}
	if in.Checker == builder.String {
		return false, refused("%s built %s; its own verdict is no check", in.Checker, in.Item)
	}
	if !Independent(in.Checker) {
		return false, refused("%s is not an independent checker (crius:lead or a qa role)", in.Checker)
	}
	pass := 0
	if in.Pass {
		pass = 1
	}
	if _, err := q.ExecContext(ctx, "insert into verdict (item, checker, pass, ref, ts) values (?,?,?,?,?)"+
		" on conflict (item, ref) do nothing", in.Item, in.Checker, pass, in.Ref, in.TS); err != nil {
		return false, err
	}
	var state string
	if err := q.QueryRowContext(ctx, "select state from item where id = ?", in.Item).Scan(&state); err != nil {
		return false, err
	}
	if state != "open" {
		return false, nil
	}
	t, err := ItemTally(ctx, q, in.Item)
	if err != nil || !t.Met {
		return false, err
	}
	var checks []AcceptCheck
	var passed []string
	for _, v := range t.Verdicts {
		if v.Pass {
			checks, passed = append(checks, AcceptCheck{1, v.Ref}), append(passed, v.Checker)
		}
	}
	err = closeItem(ctx, q, in.Item, t.Sha, checks, passed, in.Ref, "crius", in.TS)
	return err == nil, err
}

// ItemTally reads an item's gate and its checkers' newest verdicts.
func ItemTally(ctx context.Context, q execer, id string) (Tally, error) {
	var t Tally
	var gate, builder, sha sql.NullString
	if err := q.QueryRowContext(ctx, "select gate, builder, sha from item where id = ?", id).Scan(&gate, &builder,
		&sha); err != nil {
		if err == sql.ErrNoRows {
			return t, refused("%s is not a known item", id)
		}
		return t, err
	}
	t.Gate, t.Builder, t.Sha = gate.String, builder.String, sha.String
	// verdicts at or after the item's newest DONE: a re-DONE at a new sha starts the count again
	rows, err := q.QueryContext(ctx, "with since as (select coalesce(max(ts), '') ts from item_done where item = ?1),"+
		" v as (select * from verdict where item = ?1 and ts >= (select ts from since))"+
		" select checker, pass, ref, ts from v where id = (select w.id from v w where w.checker = v.checker"+
		" order by w.ts desc, w.id desc limit 1) order by ts, id", id)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Verdict
		var pass int
		if err := rows.Scan(&v.Checker, &pass, &v.Ref, &v.TS); err != nil {
			return t, err
		}
		v.Pass = pass == 1
		t.Verdicts = append(t.Verdicts, v)
		t.Checkers++
		if v.Pass {
			t.Passes++
		} else {
			t.Fails++
		}
	}
	if err := rows.Err(); err != nil {
		return t, err
	}
	t.Need = 1
	if t.Gate == GateMerge {
		t.Need = MergeCheckers
	}
	t.Met = t.Checkers >= t.Need && t.Passes > t.Fails
	return t, nil
}

// mayClose refuses to accept an item on its builder's own word: some reviewer must be someone other than the builder,
// none may be the builder, and an item with a gate needs its rule met by its independent verdicts (a merge item's
// three checkers cannot be skipped by hand).
func mayClose(ctx context.Context, q execer, item string, reviewers []string) error {
	t, err := ItemTally(ctx, q, item)
	if err != nil {
		return err
	}
	if len(reviewers) == 0 {
		return refused("%s has no reviewer; a close needs another agent's acceptance", item)
	}
	for _, r := range reviewers {
		if t.Builder != "" && r == t.Builder {
			return refused("%s built %s; its own review cannot close it", r, item)
		}
	}
	if t.Gate == GateMerge && !t.Met {
		return refused("%s is a merge item: %d of %d checkers (%d pass, %d fail); it needs %d distinct independent"+
			" checkers and more passes than fails", item, t.Checkers, t.Need, t.Passes, t.Fails, t.Need)
	}
	return nil
}

// closeItem accepts an open item: the guard, then the acceptance row, its event and the state, in the caller's
// transaction. reviewers are who checked it (the acceptance row's reviewer).
func closeItem(ctx context.Context, q execer, item, rev string, checks []AcceptCheck, reviewers []string, reviewRef,
	by, ts string) error {
	if err := mayClose(ctx, q, item, reviewers); err != nil {
		return err
	}
	var project string
	if err := q.QueryRowContext(ctx, "select project from item_v where id = ?", item).Scan(&project); err != nil {
		return err
	}
	cj, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	res, err := q.ExecContext(ctx, "insert into acceptance (item, revision, checks, reviewer, review_ref, accepted_by, ts)"+
		" values (?,?,?,nullif(?, ''),?,?,?)", item, rev, string(cj), strings.Join(reviewers, ", "), reviewRef, by, ts)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	refs, err := json.Marshal(map[string][]string{"item": {item}, "sha": {rev}})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("accepted %s on %s by %s (review %s)", item, short(rev), by, reviewRef)
	if _, err := q.ExecContext(ctx, "insert into event (ts, project, kind, actor, item, refs, text, verified, source_key)"+
		" values (?,?,'accepted',?,?,?,?,1,?)", ts, project, by, item, string(refs), text,
		fmt.Sprint("accept:", id)); err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, "update item set state = 'accepted' where id = ?", item)
	return err
}
