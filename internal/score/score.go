// Package score is crius-score: per team (bus project) and ISO week, the checked results, the share of DONE claims an
// independent check backs, tokens and quota per checked result, owner asks and escapes, from the bus logs, the owner
// queue, escapes.tsv and record.db, all read only.
//
// A checked result is one independent check (docs/RULES.md §3.4):
//   - crius:   a VERIFIED line sent by crius:lead, filed under the project it was sent to;
//   - team-qa: a VERIFIED line sent by a role that is qa or starts with qa- (store.Independent, the rule item verdicts
//     use too); any other sender's VERIFIED is a self or peer check and is left out (counted as Self);
//   - ticket:  the first full pass of ticket-check per ticket (its summary line "ticket-check <id>: N of N checks
//     passed") in tool output (see passes) or on a bus line other than a DONE, unless a counted VERIFIED line
//     already names the ticket;
//   - gate:    the first non-DONE line naming a passed batch gate per gate sha ("gate <sha8> … n/0/m" with no FAIL),
//     unless a counted VERIFIED line already names the sha.
//
// A DONE line is the builder's own words, so a pass it reports is no check. A DONE claim (not from crius:lead,
// crius:digest or crius:weekly) is checked when a crius or team-qa check of the same project at or after it names one
// of its tokens, when it names a ticket whose last full ticket-check pass is on or after its day, or when it names a
// gate sha that passed.
//
// The counting started from the research count it replaces (crius-next numbers/A1-checked-v2.sh); it is stricter on
// team QA, on DONE lines and on checks a team-qa VERIFIED already names (deep review P1-1, P2-2, P2-3).
package score

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/store"
)

// Check is one checked result; Date is the local day.
type Check struct{ Date, Project, Kind, Key string }

// Done is one DONE claim.
type Done struct {
	Date, Project string
	Checked       bool
}

// Ask is one owner ask: a NEED-OWNER bus line, or an owner-queue row that came from no bus line (a GOAL ask, a screen).
type Ask struct{ Date, Project string }

// Escape is one row of escapes.tsv (a bug found after Ready for QA), filed by the project whose bus names its ticket most.
type Escape struct{ Date, Project, Ticket string }

// Pass is a ticket's first and last full ticket-check pass (local days) and the project it is filed under.
type Pass struct{ First, Last, Project string }

type Result struct {
	Checks     []Check
	Dones      []Done
	Asks       []Ask
	Escapes    []Escape
	Self       int               // VERIFIED lines left out as self checks
	Skipped    int               // dated bus lines that do not fit the bus grammar (store.ParseLine), so not read
	Passes     map[string]Pass   // by ticket
	Vanished   int               // files gone between listing and reading a folder, skipped
	BadEscapes int               // escapes.tsv rows whose date does not parse, not counted
	Missing    map[string]string // source -> "no <path>" for a source that does not exist (bus, runs, tickets, transcripts, escapes, queue)
	Active     map[string]bool   // "week project": the project sent a dated bus line that week, or one is in its bus log (see Count)
}

// line is one dated bus line; raw is the line as written.
type line struct {
	stamp, date, typ, sender, from, role, to, text, raw string
	log, project                                        string // the bus log it is in; the sender's project, "" when none
	toks                                                []string
}

var (
	shaRe   = regexp.MustCompile(`[0-9a-f]{7,40}`)
	prRe    = regexp.MustCompile(`(?:PR ?#?|!)([0-9]{3,6})`)
	rowRe   = regexp.MustCompile(`row ([A-Za-z0-9.-]*[0-9][A-Za-z0-9.-]*)`)
	digitRe = regexp.MustCompile(`[0-9]+`)
	gateRe  = regexp.MustCompile(`gate ([0-9a-f]{8})[^—]{0,40}[ (][0-9]+/0/[0-9]+`)
	passRe  = regexp.MustCompile(`ticket-check ([0-9]{5,6}[a-z-]*): ([0-9]+) of ([0-9]+) checks passed`)
	tsRe    = regexp.MustCompile(`"timestamp":"(20[0-9T:.+Z-]+)"`)
	datedRe = regexp.MustCompile(`^20[0-9]{2}-[0-9]{2}-[0-9]{2}T`)
	dayRe   = regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}`)
)

func init() {
	// POSIX leftmost-longest, as the awk count matches
	for _, re := range []*regexp.Regexp{shaRe, prRe, rowRe, gateRe} {
		re.Longest()
	}
}

// tokens are the refs a line's text names: sha:<7 hex> (a hex run with a digit and a letter), pr:<n>, row:<id>,
// tk:<ticket> (a run of exactly five digits starting with 9, as the research count; a wider shape matches sizes and run
// ids between a DONE and a VERIFIED) and gatepass:<7 hex>. Ticket passes are looked up by numbers, not by tk.
func tokens(s string) []string {
	var out []string
	for _, t := range shaRe.FindAllString(s, -1) {
		if strings.ContainsAny(t, "0123456789") && strings.ContainsAny(t, "abcdef") {
			out = append(out, "sha:"+t[:7])
		}
	}
	for _, m := range prRe.FindAllStringSubmatch(s, -1) {
		out = append(out, "pr:"+m[1])
	}
	for _, m := range rowRe.FindAllStringSubmatch(s, -1) {
		out = append(out, "row:"+m[1])
	}
	for _, t := range digitRe.FindAllString(s, -1) {
		if len(t) == 5 && t[0] == '9' {
			out = append(out, "tk:"+t)
		}
	}
	for _, m := range gateRe.FindAllStringSubmatch(s, -1) {
		if !strings.Contains(m[0], "FAIL") {
			out = append(out, "gatepass:"+m[1][:7])
		}
	}
	return out
}

// numbers are the runs of five or six digits in s: the ticket ids a line can name. They only ever match a ticket with a
// full ticket-check pass, so a size or a run id of the same length does no harm.
func numbers(s string) []string {
	var out []string
	for _, t := range digitRe.FindAllString(s, -1) {
		if len(t) == 5 || len(t) == 6 {
			out = append(out, t)
		}
	}
	return out
}

func proj(name string) string {
	p, _, _ := strings.Cut(name, ":")
	return p
}

// readBus gives every dated line of every bus log, in time order, and each log's lines as written (log name -> lines)
// for filing tickets. Undated lines (an old HH:MM writer) are left out: their day is a guess.
func readBus(home string) (lines []line, raw map[string][]string, skipped int, err error) {
	logs, err := filepath.Glob(filepath.Join(home, "bus", "*.log"))
	if err != nil {
		return nil, nil, 0, err
	}
	raw = map[string][]string{}
	for _, path := range logs {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, 0, err
		}
		name := strings.TrimSuffix(filepath.Base(path), ".log")
		var st store.State
		for _, s := range strings.Split(string(b), "\n") {
			raw[name] = append(raw[name], s)
			l := store.ParseLine(s, &st, false)
			if l == nil {
				if datedRe.MatchString(s) {
					skipped++
				}
				continue
			}
			if l.DatedByGuess {
				continue
			}
			sender, from := l.Role, l.Role
			if l.Project != "" {
				sender, from = l.Project+":"+l.Role, l.Project
			}
			to := name
			if rs := l.Recipients(); len(rs) > 0 {
				to = proj(rs[0])
			}
			lines = append(lines, line{stamp: l.Date + "T" + l.Time, date: l.Date, typ: l.Type, sender: sender, from: from,
				role: l.Role, to: to, text: l.Text, raw: s, toks: tokens(l.Text), log: name, project: l.Project})
		}
	}
	// time order; within a minute by the whole line, as the research count's sort
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].stamp != lines[j].stamp {
			return lines[i].stamp < lines[j].stamp
		}
		return lines[i].raw < lines[j].raw
	})
	return lines, raw, skipped, nil
}

// beforeRead runs before a pass file is read; a test removes the file there to make it vanish mid-walk.
var beforeRead = func(path string) {}

// passes finds every full ticket-check pass in tool output only:
//   - bus lines other than a DONE (the line's day);
//   - run logs under runs whose name holds "ticketcheck" or "ticket-check" (as every ticket-check run log there is
//     named) and ticket-check*.txt files under state/tickets: the file's modified day (the run's time), or a date on
//     the summary line itself; a date on another line is evidence (a deploy time), not the run;
//   - in the session transcripts the playbook keeps under state/playbook/run, the result of a Bash tool call whose
//     command runs ticket-check or ticket-report (which runs ticket-check itself), on the result's "timestamp" day;
//     a tail of a bus log or a subagent's report is no run.
//
// bus/notes (a long DONE's whole text) and other state/tickets files (handovers, ready-for-qa notes) are a builder's
// own words and never count. A file gone between listing and reading is skipped and counted in vanished; a folder that
// does not exist is noted by Count.
func passes(home string, lines []line) (ps map[string]Pass, vanished int, err error) {
	ps = map[string]Pass{}
	add := func(ticket, day string) {
		p, ok := ps[ticket]
		if !ok || day < p.First {
			p.First = day
		}
		if day > p.Last {
			p.Last = day
		}
		ps[ticket] = p
	}
	scan := func(s, day string) {
		for _, m := range passRe.FindAllStringSubmatch(s, -1) {
			if m[2] == m[3] {
				add(m[1], day)
			}
		}
	}
	for _, l := range lines {
		if l.typ != "DONE" { // a DONE is the builder's own claim, not tool output
			scan(l.text, l.date)
		}
	}
	gone := func(err error) bool {
		if errors.Is(err, fs.ErrNotExist) {
			vanished++
			return true
		}
		return false
	}
	key := []byte("checks passed")
	walk := func(dir string, each func(path string, d fs.DirEntry) error) error {
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			return nil // no such folder: Count notes it as a missing source
		}
		return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if gone(err) {
					return nil
				}
				return err
			}
			if d.Type().IsRegular() {
				return each(path, d)
			}
			return nil
		})
	}
	scanFile := func(path string, d fs.DirEntry) error {
		beforeRead(path)
		b, err := os.ReadFile(path)
		if err != nil {
			if gone(err) {
				return nil
			}
			return err
		}
		if !bytes.Contains(b, key) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if gone(err) {
				return nil
			}
			return err
		}
		s := string(b)
		for _, m := range passRe.FindAllStringSubmatchIndex(s, -1) {
			if s[m[4]:m[5]] != s[m[6]:m[7]] {
				continue
			}
			start := strings.LastIndexByte(s[:m[0]], '\n') + 1
			end := len(s)
			if k := strings.IndexByte(s[m[1]:], '\n'); k >= 0 {
				end = m[1] + k
			}
			day := info.ModTime().Local().Format("2006-01-02")
			if d := dayRe.FindString(s[start:end]); d != "" {
				if _, err := time.Parse("2006-01-02", d); err == nil {
					day = d
				}
			}
			add(s[m[2]:m[3]], day)
		}
		return nil
	}
	err = walk(filepath.Join(home, "runs"), func(path string, d fs.DirEntry) error {
		if n := d.Name(); !strings.Contains(n, "ticketcheck") && !strings.Contains(n, "ticket-check") {
			return nil
		}
		return scanFile(path, d)
	})
	if err != nil {
		return nil, 0, err
	}
	err = walk(filepath.Join(home, "state", "tickets"), func(path string, d fs.DirEntry) error {
		if ok, _ := filepath.Match("ticket-check*.txt", d.Name()); !ok {
			return nil
		}
		return scanFile(path, d)
	})
	if err != nil {
		return nil, 0, err
	}
	err = walk(filepath.Join(home, "state", "playbook", "run"), func(path string, _ fs.DirEntry) error {
		beforeRead(path)
		f, err := os.Open(path)
		if err != nil {
			if gone(err) {
				return nil
			}
			return err
		}
		defer f.Close()
		return scanTranscript(f, scan)
	})
	return ps, vanished, err
}

// A transcript line as Claude Code writes it: a tool_use block in an assistant line, its tool_result in a user line.
type transcriptLine struct {
	Timestamp string `json:"timestamp"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string                   `json:"type"`
	ID        string                   `json:"id"`
	Name      string                   `json:"name"`
	ToolUseID string                   `json:"tool_use_id"`
	Input     struct{ Command string } `json:"input"`
	Content   json.RawMessage          `json:"content"`
}

// scanTranscript scans the result of each Bash tool call whose command runs ticket-check or ticket-report, on the
// result's local day.
// Lines that are not JSON or not this shape are skipped: a transcript holds many kinds of line.
// Only a line naming "ticket-" is decoded: a call that runs ticket-check or ticket-report names it in its command, and
// a result that holds a pass holds "ticket-check <id>: N of N checks passed". Lines are read in place, copied only when
// longer than the buffer. Decoding every tool line, each in a new copy, made this scan most of crius-score's time (B8:
// 4 GB of transcripts, 15 s of the 20 s run; the run now takes about 5 s).
func scanTranscript(f io.Reader, scan func(s, day string)) error {
	runs := map[string]bool{} // tool_use ids of Bash calls running ticket-check
	r := bufio.NewReaderSize(f, 1<<20)
	var long []byte // a line longer than the buffer, gathered
	inLong := false
	for {
		b, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			long, inLong = append(long, b...), true
			continue
		}
		if inLong {
			long = append(long, b...)
			b, inLong = long, false
		}
		if bytes.Contains(b, []byte("ticket-")) &&
			(bytes.Contains(b, []byte(`"tool_use"`)) || bytes.Contains(b, []byte(`"tool_result"`))) {
			var l transcriptLine
			var blocks []block
			if json.Unmarshal(b, &l) == nil && json.Unmarshal(l.Message.Content, &blocks) == nil {
				for _, c := range blocks {
					switch {
					case c.Type == "tool_use" && c.Name == "Bash" && runsTicketCheck(c.Input.Command):
						runs[c.ID] = true
					case c.Type == "tool_result" && runs[c.ToolUseID]:
						// the transcript's time is UTC; the day is the local one, as every other day here
						if at, err := time.Parse(time.RFC3339, l.Timestamp); err == nil {
							scan(resultText(c.Content), at.Local().Format("2006-01-02"))
						}
					}
				}
			}
		}
		long = long[:0]
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// resultText is a tool_result's content: a string, or the text of its text blocks.
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct{ Text string }
	json.Unmarshal(raw, &parts) // not text blocks: no text
	var out []string
	for _, p := range parts {
		out = append(out, p.Text)
	}
	return strings.Join(out, "\n")
}

// ticketProject files a ticket under the bus log that names it on the most lines; crius.log (Crius's own bus, which
// names every team's tickets) and waits.log are left out. "?" when no log names it.
func ticketProject(raw map[string][]string, ticket string) string {
	best, n := "?", 0
	re := regexp.MustCompile(`(?:^|[^0-9])` + regexp.QuoteMeta(ticket) + `(?:[^0-9]|$)`) // whole digit runs only
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "crius" || name == "waits" {
			continue
		}
		c := 0
		for _, s := range raw[name] {
			if strings.Contains(s, ticket) && re.MatchString(s) { // the cheap test first: most lines name no ticket
				c++
			}
		}
		if c > n {
			best, n = name, c
		}
	}
	return best
}

// Count reads home read only and counts every check, DONE claim, owner ask and escape.
func Count(home string) (*Result, error) {
	lines, raw, skipped, err := readBus(home)
	if err != nil {
		return nil, err
	}
	ps, vanished, err := passes(home, lines)
	if err != nil {
		return nil, err
	}
	for t, p := range ps {
		p.Project = ticketProject(raw, t)
		ps[t] = p
	}
	r := classify(lines, ps)
	r.Passes, r.Skipped, r.Vanished = ps, skipped, vanished
	r.Active = map[string]bool{}
	// a team is active in a week when it sent a line (a sender with a project) or a line is in its own bus log: the keys
	// the rows file DONEs, checks, passes and escapes under. crius.log and waits.log hold other teams' lines, as in
	// ticketProject.
	for _, l := range lines {
		if l.project != "" {
			r.Active[Week(l.date)+" "+l.project] = true
		}
		if l.log != "crius" && l.log != "waits" {
			r.Active[Week(l.date)+" "+l.log] = true
		}
	}
	r.Missing = map[string]string{}
	for _, src := range []struct{ key, what, path string }{
		{"bus", "bus dir ", filepath.Join(home, "bus")},
		{"runs", "runs dir ", filepath.Join(home, "runs")},
		{"tickets", "", filepath.Join(home, "state", "tickets")},
		{"transcripts", "", filepath.Join(home, "state", "playbook", "run")},
		{"escapes", "", filepath.Join(home, "state", "escapes.tsv")},
		{"queue", "", filepath.Join(home, "state", "owner-queue.jsonl")},
	} {
		if _, err := os.Stat(src.path); errors.Is(err, fs.ErrNotExist) {
			r.Missing[src.key] = "no " + src.what + src.path
		} else if err != nil {
			return nil, err
		}
	}

	for _, l := range lines {
		if l.typ == "NEED-OWNER" {
			r.Asks = append(r.Asks, Ask{l.date, l.from})
		}
	}
	if err := queueAsks(home, r); err != nil {
		return nil, err
	}
	if err := escapes(home, raw, r); err != nil {
		return nil, err
	}
	return r, nil
}

func classify(lines []line, ps map[string]Pass) *Result {
	r := &Result{}
	isNotClaim := map[string]bool{"crius:lead": true, "crius:digest": true, "crius:weekly": true}
	vset := map[string]string{}  // project token -> newest stamp of a crius or team-qa check naming it
	onCheck := map[string]bool{} // tokens and tickets a counted VERIFIED names: a gate or ticket pass there is no new check
	for _, l := range lines {
		if l.typ != "VERIFIED" {
			continue
		}
		kind, p := "crius", l.to
		if l.sender != "crius:lead" {
			kind, p = "team-qa", l.from
			// a builder, dev, lead or peer checking is no independent check; a bare sender is a role, lower-cased as ingest does
			if !store.Independent(strings.ToLower(l.sender)) {
				r.Self++
				continue
			}
		}
		r.Checks = append(r.Checks, Check{l.date, p, kind, l.stamp})
		for _, t := range l.toks {
			if k := p + " " + t; l.stamp > vset[k] {
				vset[k] = l.stamp
			}
			onCheck[strings.Replace(t, "gatepass:", "sha:", 1)] = true
		}
		for _, n := range numbers(l.text) {
			onCheck["tk:"+n] = true
		}
	}
	gates := map[string]bool{}
	for _, l := range lines {
		if l.typ == "DONE" { // a builder's own gate claim is no gate pass
			continue
		}
		for _, t := range l.toks {
			g, ok := strings.CutPrefix(t, "gatepass:")
			if !ok || gates[g] {
				continue
			}
			gates[g] = true
			if !onCheck["sha:"+g] {
				r.Checks = append(r.Checks, Check{l.date, l.from, "gate", g})
			}
		}
	}
	tickets := make([]string, 0, len(ps))
	for t := range ps {
		tickets = append(tickets, t)
	}
	sort.Strings(tickets)
	for _, t := range tickets {
		if !onCheck["tk:"+t] {
			r.Checks = append(r.Checks, Check{ps[t].First, ps[t].Project, "ticket", t})
		}
	}
	for _, l := range lines {
		if l.typ != "DONE" || isNotClaim[l.sender] {
			continue
		}
		ok := false
		for _, t := range l.toks {
			if strings.HasPrefix(t, "sha:") && gates[t[4:]] {
				ok = true
			}
			if s, has := vset[l.from+" "+t]; has && s >= l.stamp {
				ok = true
			}
		}
		for _, n := range numbers(l.text) {
			if p, has := ps[n]; has && p.Last >= l.date {
				ok = true
			}
		}
		r.Dones = append(r.Dones, Done{l.date, l.from, ok})
	}
	return r
}

// queueAsks adds the owner-queue rows that came from no bus line (the bus line is already counted as NEED-OWNER).
func queueAsks(home string, r *Result) error {
	b, err := os.ReadFile(filepath.Join(home, "state", "owner-queue.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i, s := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(s) == "" {
			continue
		}
		var row ownerqueue.Row
		if err := json.Unmarshal([]byte(s), &row); err != nil {
			return errors.New("owner-queue.jsonl line " + strconv.Itoa(i+1) + ": " + err.Error())
		}
		if row.Log != "" || len(row.Opened) < 10 {
			continue
		}
		r.Asks = append(r.Asks, Ask{row.Opened[:10], strings.ToLower(proj(row.From))})
	}
	return nil
}

func escapes(home string, raw map[string][]string, r *Result) error {
	b, err := os.ReadFile(filepath.Join(home, "state", "escapes.tsv"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, s := range strings.Split(string(b), "\n") {
		f := strings.Split(s, "\t")
		if len(f) < 2 || f[0] == "date" || strings.TrimSpace(s) == "" {
			continue
		}
		day, ticket := strings.TrimSpace(f[0]), strings.TrimSpace(f[1])
		if _, err := time.Parse("2006-01-02", day); err != nil {
			r.BadEscapes++
			continue
		}
		p := "?"
		if ticket != "" {
			p = ticketProject(raw, ticket)
		}
		r.Escapes = append(r.Escapes, Escape{day, p, ticket})
	}
	return nil
}

// Week is the ISO week of a local day, as 2026-W49; "" for a day that does not parse.
func Week(day string) string {
	d, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	y, w := d.ISOWeek()
	return strconv.Itoa(y) + "-W" + pad(w)
}

func pad(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// Row is one team's week.
type Row struct {
	Week      string         `json:"week"`
	Project   string         `json:"project"`
	Dones     int            `json:"dones"`         // DONE claims
	Checked   int            `json:"checked_dones"` // DONE claims a check backs
	Kinds     map[string]int `json:"checks"`        // checked results by kind
	OwnerAsks int            `json:"owner_asks"`
	Escapes   int            `json:"escapes"`
	Tokens    *int64         `json:"tokens"`                      // filled by Report from record.db; nil: it holds no request of the team that week
	LongCtx   *float64       `json:"spend_pct_ctx_over_100k"`     // % of the list-price spend in requests above CtxAbove context; nil: n/a
	Unpriced  int            `json:"unpriced_requests,omitempty"` // requests with no list price, left out of LongCtx
}

// Checks is the row's checked results.
func (w Row) Checks() int {
	n := 0
	for _, v := range w.Kinds {
		n += v
	}
	return n
}

// Rows groups a result per ISO week and project, in that order.
func Rows(r *Result) []Row {
	m := map[string]*Row{}
	at := func(day, project string) *Row {
		k := Week(day) + " " + project
		if m[k] == nil {
			m[k] = &Row{Week: Week(day), Project: project, Kinds: map[string]int{}}
		}
		return m[k]
	}
	for _, c := range r.Checks {
		at(c.Date, c.Project).Kinds[c.Kind]++
	}
	for _, d := range r.Dones {
		w := at(d.Date, d.Project)
		w.Dones++
		if d.Checked {
			w.Checked++
		}
	}
	for _, a := range r.Asks {
		at(a.Date, a.Project).OwnerAsks++
	}
	for _, e := range r.Escapes {
		at(e.Date, e.Project).Escapes++
	}
	return sorted(m)
}

func sorted(m map[string]*Row) []Row {
	out := make([]Row, 0, len(m))
	for _, w := range m {
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Week != out[j].Week {
			return out[i].Week < out[j].Week
		}
		return out[i].Project < out[j].Project
	})
	return out
}

// runsTicketCheck says whether a Bash command runs ticket-check: directly, or through ticket-report, which runs every
// check itself, prints the same summary line and refuses unless all pass.
func runsTicketCheck(command string) bool {
	return strings.Contains(command, "ticket-check") || strings.Contains(command, "ticket-report")
}
