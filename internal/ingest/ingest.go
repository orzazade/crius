// Package ingest is crius-ingest v1 (design §5): transcripts, git, bus and team logs, files -> durable rows.
// It uses no model tokens.
//
// Rules: a cursor moves only in the same transaction as its rows (and the session roll-up and alerts those rows
// raise); a line without its newline waits; a shorter file or a new inode is rescanned (keys dedupe); a request
// keeps the max of each token field over its records; unknown line shapes are counted and alerted, never skipped
// quietly. Prompt text, tool output and assistant text are never stored: only counts, times, ids and the
// allowlisted provenance tag. Every stored text is redacted.
package ingest

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/orzazade/crius/internal/redact"
	"github.com/orzazade/crius/internal/store"
)

const (
	exitPartial     = 3
	exitUnavailable = 4
	exitBusy        = 75
)

type Stats struct {
	Status   string
	Warnings []string
	// PartialBecause holds each warning that made the run partial, short; the run is partial exactly when it has one
	// (12-01: Crius blamed the unknown types for a partial run whose reason was a git warning on another line).
	PartialBecause                                   []string `json:",omitempty"`
	UnknownTypes                                     map[string]int
	BadLines, Redactions, Synthetic, SessionsTouched int
	StepRuns, DecisionChecks                         int            // steps.go: heavy runs read, decisions checked
	StepUnwatched                                    map[string]int // steps.go: runs not watched (cut, no full name) per "<log>:<script>"
	T3Samples                                        int            // t3quota.go: new quota samples from T3's logs
	T3Skipped                                        map[string]int `json:",omitempty"` // t3quota.go: samples no record places, per reason
	// DeadLinks: transcript links whose target retention deleted (transcripts.go), skipped and named in Warnings.
	DeadLinks int `json:",omitempty"`
	// items.go: DONE lines whose evidence filed an item, ones whose evidence opened none (counted in one warning), and
	// items accepted by their verdicts
	DoneFiled, DoneNoItem, ItemsAccepted int `json:",omitempty"`
}

type runner struct {
	home    string
	db      *sql.DB
	cfg     *config
	st      *Stats
	touched map[string]bool
	// worktrees: each session's recorded git worktree (store.Worktrees), read at the start and again by recordWorktrees.
	worktrees map[string]*store.Worktree
	items     itemNotes // items.go: what it skipped this run, one warning per kind
}

func utcNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func (r *runner) warn(partial bool, format string, args ...any) {
	msg, _ := redact.Redact(fmt.Sprintf(format, args...))
	r.st.Warnings = append(r.st.Warnings, msg)
	if partial {
		r.st.addReason(msg)
	}
}

// addReason adds a warning that makes the run partial, as one short line: the home folder as ~, spaces and new lines
// as one space (git's stderr has two lines), at most 200 characters, and once only.
func (st *Stats) addReason(w string) {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		w = strings.ReplaceAll(w, h+"/", "~/")
	}
	w = strings.Join(strings.Fields(w), " ")
	if r := []rune(w); len(r) > 200 {
		w = string(r[:199]) + "…"
	}
	if !slices.Contains(st.PartialBecause, w) {
		st.PartialBecause = append(st.PartialBecause, w)
	}
	st.Status = "partial"
}

// markPartial makes the run partial for a reason found after Run recorded it (the backup), on its source_run row too,
// so the watchdog and the reports read the same reason as the log line (review 12-01).
func markPartial(home string, st *Stats, reason string) error {
	reason, _ = redact.Redact(reason) // stored, like every warning
	st.Warnings = append(st.Warnings, reason)
	st.addReason(reason)
	stats, err := json.Marshal(st)
	if err != nil {
		return err
	}
	db, err := store.Open(home)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("update source_run set status = ?, stats = ? where id = (select max(id) from source_run)", st.Status,
		string(stats))
	return err
}

// text redacts and shortens a value before it is stored.
func (r *runner) text(s string) string { return fit(r.redacted(s)) }

func (r *runner) redacted(s string) string {
	s, n := redact.Redact(strings.ToValidUTF8(s, "�"))
	r.st.Redactions += n
	return s
}

// fit cuts a value to a bus line's text limit.
func fit(s string) string {
	if utf8.RuneCountInString(s) > store.MaxLen {
		s = string([]rune(s)[:store.MaxLen])
	}
	return s
}

type cursor struct {
	inode, offset int64
	state, sha    string
}

func getCursor(tx *sql.Tx, source, resource string) (cursor, error) {
	var c cursor
	var state, sha sql.NullString
	var inode sql.NullInt64
	err := tx.QueryRow("select inode, offset, state, sha from coverage where source=? and resource=?",
		source, resource).Scan(&inode, &c.offset, &state, &sha)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor{}, nil
	}
	c.inode, c.state, c.sha = inode.Int64, state.String, sha.String
	return c, err
}

func saveCursor(tx *sql.Tx, source, resource string, c cursor, rows int) error {
	_, err := tx.Exec("insert into coverage (source, resource, inode, offset, state, sha, last_ok, rows)"+
		" values (?,?,?,?,?,?,?,?) on conflict(source, resource) do update set inode=excluded.inode,"+
		" offset=excluded.offset, state=excluded.state, sha=excluded.sha, last_ok=excluded.last_ok,"+
		" rows=coverage.rows+excluded.rows", source, resource, c.inode, c.offset, nullable(c.state), nullable(c.sha),
		utcNow(), rows)
	return err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type event struct {
	ts, kind, key, session, project, actor, item, text string
	to                                                 string // a VERIFIED line's recipients, kept in refs "to"
	hasText                                            bool
	refs                                               map[string][]string
}

func (r *runner) event(tx *sql.Tx, e event) error {
	var refs, text any
	clean := map[string][]string{}
	for k, vs := range e.refs {
		for _, v := range vs {
			clean[k] = append(clean[k], r.text(v))
		}
	}
	if e.to != "" {
		clean["to"] = r.names(e.to)
	}
	if len(clean) > 0 {
		b, err := json.Marshal(clean)
		if err != nil {
			return err
		}
		refs = string(b)
	}
	if e.hasText {
		text = r.text(e.text)
	}
	// A key stored as malformed takes the parse when the line reads well now (a newer bus type list); any other
	// stored row stays as it is.
	_, err := tx.Exec("insert into event (ts, project, kind, actor, session, item, refs, text, taint,"+
		" verified, source_key) values (?,?,?,?,?,?,?,?,0,0,?) on conflict(source_key) do update set"+
		// A line still malformed keeps the time it was first read: the report counts it once, not after every re-read.
		" ts=case when excluded.kind='malformed' then coalesce(event.ts, excluded.ts) else excluded.ts end,"+
		" project=excluded.project, kind=excluded.kind, actor=excluded.actor, session=excluded.session,"+
		" item=excluded.item, refs=excluded.refs, text=excluded.text where event.kind='malformed'",
		nullable(e.ts), nullable(e.project), e.kind, nullable(r.text(e.actor)), nullable(e.session),
		nullable(r.text(e.item)), refs, text, e.key)
	if err != nil {
		return err
	}
	// A stored row of the same kind takes the refs the rules give now: a re-read after a lineVersion change fills what
	// older rules left out. A line that reads as malformed now keeps its row and refs (review of 0f331cc).
	_, err = tx.Exec("update event set refs=? where source_key=? and kind=? and refs is not ?", refs, e.key, e.kind, refs)
	return err
}

// RedactName is the one rule for a bus sender or recipient; never split a name before redacting it (twice a split
// let password:hunter2 through). A configured project's name is not a secret, so only its role is redacted when the
// role is a slug: redaction of the whole would take token-service:lead for a key and its value. Any other name is
// redacted whole, so password:hunter2 loses its value, a slug-shaped token (xoxb-…) is caught and a URL keeps the
// scheme its credential pattern needs. A name is never cut: a cut would make two recipients one.
func RedactName(s string, known func(slug string) bool, redacted func(string) string) string {
	if p, role, ok := strings.Cut(s, ":"); ok && known(p) && store.Slug.MatchString(role) {
		return p + ":" + redacted(role)
	}
	return redacted(s)
}

func (r *runner) name(s string) string { return RedactName(s, r.cfg.known, r.redacted) }

// names redacts a line's recipients one by one ("a, b"; ParseLine takes several only when each is a plain name).
func (r *runner) names(to string) []string {
	var out []string
	for _, s := range (&store.Line{To: to}).Recipients() {
		out = append(out, r.name(s))
	}
	return out
}

// queueAlert records an alert in the caller's transaction; flushAlerts posts it. One alert per key, ever.
func (r *runner) queueAlert(tx *sql.Tx, key, text string) error {
	return r.queueLine(tx, key, "ALERT", "crius", "crius", text)
}

// queueLine is queueAlert for a line of type typ on log's bus, sent to to.
func (r *runner) queueLine(tx *sql.Tx, key, typ, log, to, text string) error {
	_, err := r.queueNew(tx, key, typ, log, to, text)
	return err
}

// queueNew is queueLine, saying whether the line is new: false when its key was queued before.
func (r *runner) queueNew(tx *sql.Tx, key, typ, log, to, text string) (bool, error) {
	res, err := tx.Exec("insert or ignore into alert (key, ts, text, line_type, log, recipient) values (?,?,?,?,?,?)",
		key, utcNow(), r.text(text), typ, log, to)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *runner) flushAlerts() {
	rows, err := r.db.Query(`select key, text, coalesce(line_type, 'ALERT'), coalesce(log, 'crius'),
		coalesce(recipient, 'crius') from alert where sent is null order by ts, key`)
	if err != nil {
		r.warn(true, "cannot read the alert queue: %v", err)
		return
	}
	var pending [][5]string
	for rows.Next() {
		var a [5]string
		if err := rows.Scan(&a[0], &a[1], &a[2], &a[3], &a[4]); err != nil {
			rows.Close()
			r.warn(true, "cannot read the alert queue: %v", err)
			return
		}
		pending = append(pending, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.warn(true, "cannot read the alert queue: %v", err)
		return
	}
	// A row that cannot be posted holds back the later rows of its bus and the rows keyed under it (a PAUSE's NEED says
	// it was posted), not the other buses (review round 13).
	heldLogs, heldKeys := map[string]bool{}, []string{}
	for _, a := range pending {
		if heldLogs[a[3]] || slices.ContainsFunc(heldKeys, func(k string) bool { return strings.HasPrefix(a[0], k+":") }) {
			continue
		}
		// Posted as one bus line whatever the row holds: a long or multi-line row must not block the queue.
		text := fit(strings.NewReplacer("\r", " ", "\n", " ").Replace(a[1]))
		line, err := store.FormatLine(a[2], "crius", "ingest", text, a[4], time.Now())
		if err == nil {
			err = store.AppendLine(r.home, a[3], line)
		}
		if errors.Is(err, store.ErrRemoteCopy) {
			// That bus lives on another machine: the line can never go out from here, so retrying it would keep every
			// run partial. Crius is told once on its own bus, the wrapper before the text (fit cuts the end), and the
			// row is done.
			line, err = store.FormatLine("ALERT", "crius", "ingest", fit(fmt.Sprintf("%s to %s not delivered (%v); its text: %s",
				a[2], a[4], err, text)), "crius:lead", time.Now())
			if err == nil {
				err = store.AppendLine(r.home, "crius", line)
			}
		}
		if err == nil {
			_, err = r.db.Exec("update alert set sent=? where key=?", utcNow(), a[0])
		}
		if err != nil {
			r.warn(true, "cannot post alert %s: %v", a[0], err)
			heldLogs[a[3]], heldKeys = true, append(heldKeys, a[0])
		}
	}
}

func inodeOf(fi os.FileInfo) int64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int64(st.Ino)
	}
	return 0
}

// scanLines calls fn for each complete line after the cursor; a line without its newline is left for later.
// It rescans from 0 when the file was replaced (new inode) or truncated (shorter than the cursor).
func scanLines(path string, c cursor, fn func(pos int64, line []byte) error) (next cursor, n int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return c, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return c, 0, err
	}
	ino, offset := inodeOf(fi), c.offset
	if ino != c.inode || fi.Size() < offset {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return c, 0, err
	}
	br := bufio.NewReaderSize(f, 1<<20)
	pos := offset
	for {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return c, n, err
		}
		if err := fn(pos, line); err != nil {
			return c, n, err
		}
		pos += int64(len(line))
		n++
	}
	return cursor{inode: ino, offset: pos, state: c.state, sha: c.sha}, n, nil
}

// inTx runs fn in one transaction: commit on success, rollback on error.
func (r *runner) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Run reads every source once. The caller holds the writer lock.
func Run(home string) (*Stats, error) {
	cfg, err := loadConfig(home)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(home)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := repriceIfChanged(db); err != nil {
		return nil, fmt.Errorf("reprice: %w", err)
	}
	r := &runner{home: home, db: db, cfg: cfg, st: &Stats{UnknownTypes: map[string]int{}}, touched: map[string]bool{}}
	if r.worktrees, err = store.Worktrees(db); err != nil {
		return nil, err
	}
	started := utcNow()
	r.ingestTranscripts()
	r.ingestGit()
	r.bindReviews()
	r.ingestLogs()
	r.bindVerdicts()
	r.ingestFiles()
	r.ingestQuota()
	r.ingestSteps()
	r.contextAlerts()
	r.flushAlerts()
	var unpriced int
	if err := db.QueryRow("select count(*) from request where cost_list_usd is null").Scan(&unpriced); err != nil {
		return nil, err
	}
	if unpriced > 0 {
		r.warn(false, "%d requests have a model with no list price", unpriced)
	}
	r.st.SessionsTouched = len(r.touched)
	r.st.Status = "complete"
	if len(r.st.PartialBecause) > 0 {
		r.st.Status = "partial"
	}
	stats, err := json.Marshal(r.st)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("insert into source_run (started, finished, status, stats) values (?,?,?,?)",
		started, utcNow(), r.st.Status, string(stats)); err != nil {
		return nil, err
	}
	return r.st, nil
}

// Main is crius-ingest: leak test, writer lock, one run, the daily backup, and the heartbeat after a complete run.
func Main(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = redact.Writer{W: stdout}, redact.Writer{W: stderr}
	fs := flag.NewFlagSet("crius-ingest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", os.Getenv("CRIUS_REPO"), "the crius checkout the leak test scans")
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return 2
	}
	if *repo == "" {
		fmt.Fprintln(stderr, "crius-ingest needs --repo or $CRIUS_REPO")
		return 2
	}
	home := store.Home()
	if fi, err := os.Stat(filepath.Join(home, "state")); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "unavailable: %s is missing; run crius-rec init\n", home)
		return exitUnavailable
	}
	if err := store.MakeSubdirs(home); err != nil {
		fmt.Fprintf(stderr, "unavailable: %v\n", err)
		return exitUnavailable
	}
	if problems := store.LeakProblems(home, *repo); len(problems) > 0 {
		fmt.Fprintln(stderr, "unavailable: git-leak test failed; ingest refused")
		for _, p := range problems {
			fmt.Fprintf(stderr, "  %s\n", p)
		}
		return exitUnavailable
	}
	unlock, err := store.WriterLock(home, false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		fmt.Fprintln(stderr, "busy: another writer holds the lock")
		return exitBusy
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	defer unlock()
	st, err := Run(home)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if _, err := BackupIfDue(home, time.Now()); err != nil {
		if merr := markPartial(home, st, fmt.Sprintf("backup failed: %v", err)); merr != nil {
			fmt.Fprintf(stderr, "error: the backup failure is not on the run's row: %v\n", merr)
		}
	}
	if st.Status == "complete" {
		hb, tmp := filepath.Join(home, "heartbeat"), filepath.Join(home, ".heartbeat.tmp")
		if err := os.WriteFile(tmp, []byte(utcNow()+"\n"), 0o600); err != nil {
			fmt.Fprintf(stderr, "error: heartbeat: %v\n", err)
			return 1
		}
		if err := os.Rename(tmp, hb); err != nil {
			fmt.Fprintf(stderr, "error: heartbeat: %v\n", err)
			return 1
		}
	}
	types := make([]string, 0, len(st.UnknownTypes))
	for t, n := range st.UnknownTypes {
		types = append(types, fmt.Sprintf("%s=%d", t, n))
	}
	sort.Strings(types)
	unwatched := make([]string, 0, len(st.StepUnwatched))
	for s, n := range st.StepUnwatched {
		unwatched = append(unwatched, fmt.Sprintf("%s=%d", s, n))
	}
	sort.Strings(unwatched)
	status := st.Status
	if len(st.PartialBecause) > 0 {
		status += " because: " + store.JoinReasons(st.PartialBecause) + " |"
	}
	fmt.Fprintf(stdout, "%s %s sessions=%d unknown=%v bad=%d synthetic=%d redactions=%d warnings=%d deadlinks=%d steps=%d unwatched=%v\n", utcNow(),
		status, st.SessionsTouched, types, st.BadLines, st.Synthetic, st.Redactions, len(st.Warnings), st.DeadLinks, st.StepRuns, unwatched)
	for i, w := range st.Warnings {
		if i == 20 {
			fmt.Fprintf(stdout, "  ... %d more\n", len(st.Warnings)-20)
			break
		}
		fmt.Fprintf(stdout, "  %s\n", w)
	}
	if st.Status != "complete" {
		return exitPartial
	}
	return 0
}
