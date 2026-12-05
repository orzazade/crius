package ingest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/store"
)

// knownTypes are every top-level line type seen in real transcripts (Claude Code 2.x; list started 2026-10-16). Others
// are counted; they are alerted only when they carry a field ingest makes rows from (see dataKeys).
var knownTypes = map[string]bool{}

func init() {
	for _, t := range strings.Fields(`assistant user system attachment atis-latch last-prompt mode permission-mode
		queue-operation custom-title agent-name api-request-blob api-request agent-setting ai-title bridge-session
		file-history-snapshot file-history-delta cost-state api-request-shape artifact-autoreact-ledger
		artifact-comment-monitor summary fork-context-ref frame-link started result launched pr-link dev-mods repl-mode session-owner`) {
		knownTypes[t] = true
	}
}

var (
	tagRe       = regexp.MustCompile(`(?m)^\[crius((?: [a-z]+=[^\s\]]+)+)\][ \t]*$`)
	commitOutRe = regexp.MustCompile(`(?m)^\[([^\]\s]+)(?: \(root-commit\))? ([0-9a-f]{7,40})\] `)
	hookErrRe   = regexp.MustCompile(`(?i)hook|blocked|denied`)
	tagFields   = map[string]*regexp.Regexp{
		"account": regexp.MustCompile(`^(max|enterprise)$`), "project": store.Slug, "role": store.Slug,
		"parent": regexp.MustCompile(`^[0-9a-f-]{8,36}$`), "item": regexp.MustCompile(`^[a-z0-9][a-z0-9-]*#\d+$`),
	}
)

// parseTag returns the last valid provenance tag line in a prompt, or nil. Only allowlisted fields pass.
func parseTag(text string) map[string]string {
	var found map[string]string
	for _, m := range tagRe.FindAllStringSubmatch(text, -1) {
		fields, ok := map[string]string{}, true
		for _, kv := range strings.Fields(m[1]) {
			k, v, _ := strings.Cut(kv, "=")
			re := tagFields[k]
			if re == nil || !re.MatchString(v) {
				ok = false
				break
			}
			fields[k] = v
		}
		if ok && fields["account"] != "" && fields["project"] != "" && fields["role"] != "" {
			found = fields
		}
	}
	return found
}

type txLine struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	Timestamp        string          `json:"timestamp"`
	UUID             string          `json:"uuid"`
	RequestID        string          `json:"requestId"`
	IsSidechain      bool            `json:"isSidechain"`
	IsMeta           bool            `json:"isMeta"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	CWD              string          `json:"cwd"`
	CustomTitle      string          `json:"customTitle"`
	Origin           json.RawMessage `json:"origin"`
	TurnOrigin       json.RawMessage `json:"turnOrigin"`
	Message          json.RawMessage `json:"message"`
}

type txMessage struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	Usage *struct {
		In            int64 `json:"input_tokens"`
		Out           int64 `json:"output_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		CacheWrite    int64 `json:"cache_creation_input_tokens"`
		CacheCreation struct {
			H1 int64 `json:"ephemeral_1h_input_tokens"`
			M5 int64 `json:"ephemeral_5m_input_tokens"`
		} `json:"cache_creation"`
	} `json:"usage"`
	Content json.RawMessage `json:"content"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type reqAgg struct {
	first, last, model, uuid    string
	in, out, cr, cw, cw1h, cw5m int64
}

// dataKeys are the top-level fields ingest makes rows from: message (turns, tool use, usage), requestId (requests),
// attachment (credential_org), customTitle (session title, which files the session) and subtype (compactions). A line of an unknown type with none of them is a marker: it is counted, not alerted, so
// each new marker Claude Code adds does not need a release. A timestamp alone does not count: known markers such as
// api-request and queue-operation carry one, and ingest reads times only from lines it records.
var dataKeys = []string{"message", "requestId", "attachment", "customTitle", "subtype"}

// carriesData reports whether a line has a non-null field from dataKeys. A line that is not a JSON object (a bare
// null included) reports true, so it is never passed off as a marker.
func carriesData(raw []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return true
	}
	for _, k := range dataKeys {
		if v, ok := m[k]; ok && strings.TrimSpace(string(v)) != "null" {
			return true
		}
	}
	return false
}

func isObject(raw json.RawMessage) bool {
	s := strings.TrimLeft(string(raw), " \t\r\n")
	return strings.HasPrefix(s, "{")
}

func (r *runner) ingestTranscripts() {
	for _, rt := range r.cfg.roots {
		// WalkDir does not follow a root that is a symlink, so resolve it first.
		real, err := filepath.EvalSymlinks(rt.path)
		if err != nil {
			r.warn(true, "cannot read %s: %v", rt.path, err)
			continue
		}
		rt.path = real
		err = filepath.WalkDir(rt.path, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				r.warn(true, "cannot read %s: %v", path, err)
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if skipTranscriptDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".jsonl") {
				// A session moved between accounts is a link; retention in the other account can delete its target (12-06).
				// Retention deletes files, not folders: a target whose folder is gone too stays partial (a renamed account
				// folder must not pass as a clean run).
				if d.Type()&fs.ModeSymlink != 0 {
					if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) && targetFolderExists(path) {
						r.st.DeadLinks++
						r.warn(false, "skipped %s: it links to a transcript that no longer exists", path)
						return nil
					}
				}
				if err := r.transcriptFile(rt, path); err != nil {
					r.warn(true, "cannot ingest %s: %v", path, err)
				}
				if err := r.orgFile(rt, path); err != nil {
					r.warn(true, "cannot read the organization lines of %s: %v", path, err)
				}
			}
			return nil
		})
		if err != nil {
			r.warn(true, "cannot walk %s: %v", rt.path, err)
		}
	}
	if err := r.recordWorktrees(); err != nil {
		r.warn(true, "recording the git worktrees sessions ran in: %v", err)
	}
	if err := r.refile(); err != nil {
		r.warn(true, "re-filing sessions by folder or title: %v", err)
	}
}

// recordWorktrees records, for each session not yet recorded, the linked git worktree rollUp saw this run, else the one
// its folder is in now (none included), and that worktree's main checkout, so the session keeps its main repo's project once the worktree is
// removed, and a folder made a worktree later moves no session (projectForCwd).
func (r *runner) recordWorktrees() error {
	rows, err := r.db.Query("select id, cwd from session where cwd is not null and id not in (select session from session_worktree)")
	if err != nil {
		return err
	}
	found, seen := map[string]store.Worktree{}, map[string]store.Worktree{}
	for rows.Next() {
		var id, cwd string
		if err := rows.Scan(&id, &cwd); err != nil {
			rows.Close()
			return err
		}
		if w := r.worktrees[id]; w != nil {
			found[id] = *w
			continue
		}
		w, ok := seen[cwd]
		if !ok {
			w.Path, w.Main = worktreeOf(cwd)
			seen[cwd] = w
		}
		found[id] = w
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(found) == 0 {
		return err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for id, w := range found {
		if _, err := tx.Exec("insert or ignore into session_worktree (session, path, main) values (?, ?, ?)", id, w.Path, w.Main); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	r.worktrees, err = store.Worktrees(r.db)
	return err
}

// orgFile reads the lines of a main transcript that name the session's organization (credential_org) into org_seen.
// It keeps its own cursor, so transcripts read before it existed are read once more, for these lines only.
func (r *runner) orgFile(rt root, path string) error {
	rel, err := filepath.Rel(rt.path, path)
	if err != nil {
		return err
	}
	if slices.Contains(strings.Split(rel, string(filepath.Separator)), "subagents") {
		return nil // a subagent runs on its session's login
	}
	sid := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	pathKey := sha1Hex([]byte(path))[:12]
	return r.inTx(func(tx *sql.Tx) error {
		c, err := getCursor(tx, "transcript-org", path)
		if err != nil {
			return err
		}
		next, n, err := scanLines(path, c, func(pos int64, raw []byte) error {
			if !bytes.Contains(raw, []byte(`"credential_org"`)) {
				return nil
			}
			var o struct {
				Type, Timestamp string
				Attachment      struct {
					Type string
					Org  string `json:"organizationUuid"`
				}
			}
			if json.Unmarshal(raw, &o) != nil || o.Type != "attachment" || o.Attachment.Type != "credential_org" {
				return nil // bad JSON is counted by transcriptFile; another line only mentions the word
			}
			if o.Attachment.Org == "" || o.Timestamp == "" {
				r.warn(true, "%s: a credential_org line without its organization or time", filepath.Base(path))
				return nil
			}
			_, err := tx.Exec("insert or ignore into org_seen (source_key, session, ts, org) values (?,?,?,?)",
				fmt.Sprintf("org:%s:%d", pathKey, pos), sid, o.Timestamp, o.Attachment.Org)
			return err
		})
		if err != nil || next == c {
			return err
		}
		return saveCursor(tx, "transcript-org", path, next, n)
	})
}

// refile re-derives the filing of sessions filed by their folder or title when projects.toml or the title rules now
// file them differently. rollUp runs only for a file with new lines, so without this a finished session keeps a stale
// project or role.
func (r *runner) refile() error {
	// A registered session's events from before its first tag are filed by its folder too.
	// The role of a registered session is its tag's: '' leaves it out of the comparison.
	rows, err := r.db.Query("select id, coalesce(cwd,''), coalesce(title,''), coalesce(project,''), role from session" +
		" where attrib_source in ('cwd','title','unknown') union select distinct s.id, coalesce(s.cwd,''), coalesce(s.title,'')," +
		" coalesce(e.project,''), '' from (select session, min(from_ts) f from assignment group by session) a join session s" +
		" on s.id = a.session join event e on e.session = a.session and e.ts < a.f")
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var id, cwd, title, project, role string
		if err := rows.Scan(&id, &cwd, &title, &project, &role); err != nil {
			rows.Close()
			return err
		}
		filed, titleRole, _ := r.cfg.filing(cwd, title, r.worktrees[id])
		if (filed != project || role != "" && titleRole != role) && !slices.Contains(stale, id) {
			stale = append(stale, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(stale) == 0 {
		return err
	}
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sid := range stale {
		if err := r.rollUp(tx, sid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *runner) transcriptFile(rt root, path string) error {
	rel, err := filepath.Rel(rt.path, path)
	if err != nil {
		return err
	}
	parts := strings.Split(rel, string(filepath.Separator))
	sub := false
	for _, p := range parts {
		sub = sub || p == "subagents"
	}
	sid := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	qsrc, agent := "main", ""
	if sub {
		if len(parts) < 2 {
			return fmt.Errorf("subagent file outside a session folder")
		}
		sid = parts[1]
		qsrc = "subagent:unknown"
		var meta struct {
			AgentType string `json:"agentType"`
		}
		if b, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil &&
			json.Unmarshal(b, &meta) == nil && meta.AgentType != "" {
			agent = truncate(r.text(meta.AgentType), 40)
			qsrc = "subagent:" + agent
		}
	}
	return r.inTx(func(tx *sql.Tx) error {
		c, err := getCursor(tx, "transcript", path)
		if err != nil {
			return err
		}
		reqs := map[string]*reqAgg{}
		var order []string
		var first, last, cwd, title string
		unknown, unknownData := map[string]int{}, map[string]bool{}
		bad := 0
		next, n, err := scanLines(path, c, func(pos int64, raw []byte) error {
			var o txLine
			if err := json.Unmarshal(raw, &o); err != nil {
				bad++
				return nil
			}
			if !knownTypes[o.Type] {
				t := truncate(o.Type, 40)
				unknown[t]++
				if carriesData(raw) {
					unknownData[t] = true
				}
				return nil
			}
			ts := o.Timestamp
			if !sub {
				if o.Type == "custom-title" && o.CustomTitle != "" {
					title = r.text(o.CustomTitle)
				}
				if ts != "" && (o.Type == "user" || o.Type == "assistant" || o.Type == "system") {
					if first == "" || ts < first {
						first = ts
					}
					if ts > last {
						last = ts
					}
					if cwd == "" {
						cwd = r.text(o.CWD)
					}
				}
			}
			var m txMessage
			if isObject(o.Message) {
				if err := json.Unmarshal(o.Message, &m); err != nil {
					bad++
					return nil
				}
			}
			switch {
			case o.Type == "assistant":
				req := o.RequestID
				if req == "" {
					req = m.ID
				}
				if m.Usage != nil && req != "" && m.Model == "<synthetic>" {
					r.st.Synthetic++
				} else if m.Usage != nil && req != "" && (sub || !o.IsSidechain) {
					a := reqs[req]
					if a == nil {
						a = &reqAgg{first: ts, last: ts, uuid: o.UUID}
						reqs[req] = a
						order = append(order, req)
					}
					if a.model == "" {
						a.model = r.text(m.Model)
					}
					if ts != "" {
						if a.first == "" || ts < a.first {
							a.first = ts
						}
						if ts > a.last {
							a.last = ts
						}
					}
					u := m.Usage
					a.in, a.out, a.cr, a.cw = max(a.in, u.In), max(a.out, u.Out), max(a.cr, u.CacheRead), max(a.cw, u.CacheWrite)
					a.cw1h, a.cw5m = max(a.cw1h, u.CacheCreation.H1), max(a.cw5m, u.CacheCreation.M5)
				}
				var blocks []block
				if json.Unmarshal(m.Content, &blocks) == nil {
					for _, b := range blocks {
						if b.Type == "tool_use" && b.Name == "AskUserQuestion" {
							if err := r.event(tx, event{ts: ts, kind: "ask_user", key: "tx:ask:" + b.ID, session: sid}); err != nil {
								return err
							}
						}
					}
				}
			case o.Type == "user":
				return r.userLine(tx, o, m, sid, sub)
			case o.Type == "system" && o.Subtype == "compact_boundary" && !sub:
				return r.event(tx, event{ts: ts, kind: "compaction", key: "tx:" + o.UUID, session: sid})
			}
			return nil
		})
		if err != nil {
			return err
		}
		if next == c {
			return nil
		}
		for _, req := range order {
			if err := upsertRequest(tx, req, sid, qsrc, path, reqs[req]); err != nil {
				return err
			}
		}
		if !sub && (first != "" || title != "") {
			if _, err := tx.Exec("insert into session (id, persona, started, ended, cwd, title, transcript_path)"+
				" values (?,?,?,?,?,?,?) on conflict(id) do update set"+
				" started=coalesce(min(session.started, excluded.started), session.started, excluded.started),"+
				" ended=coalesce(max(session.ended, excluded.ended), session.ended, excluded.ended),"+
				" cwd=coalesce(session.cwd, excluded.cwd), title=coalesce(excluded.title, session.title)",
				sid, rt.persona, nullable(first), nullable(last), nullable(cwd), nullable(title), path); err != nil {
				return err
			}
		}
		if reviewers[agent] {
			if err := r.reviewAnswers(tx, path, sid, agent); err != nil {
				return err
			}
		}
		if err := r.rollUp(tx, sid); err != nil {
			return err
		}
		for t, k := range unknown {
			r.st.UnknownTypes[t] += k
			if !unknownData[t] {
				continue
			}
			if err := r.queueAlert(tx, "unknown-type:"+t, fmt.Sprintf("unknown transcript line type '%s' (%d lines in %s);"+
				" Claude Code format may have changed; rows from these lines are missing", t, k, filepath.Base(path))); err != nil {
				return err
			}
		}
		if bad > 0 {
			r.st.BadLines += bad
			if err := r.queueAlert(tx, "bad-json:"+path, fmt.Sprintf("%d transcript lines in %s are not valid JSON;"+
				" they were skipped", bad, filepath.Base(path))); err != nil {
				return err
			}
		}
		r.touched[sid] = true
		return saveCursor(tx, "transcript", path, next, n)
	})
}

func (r *runner) userLine(tx *sql.Tx, o txLine, m txMessage, sid string, sub bool) error {
	ts := o.Timestamp
	var blocks []block
	isList := json.Unmarshal(m.Content, &blocks) == nil
	hasResult := false
	for _, b := range blocks {
		hasResult = hasResult || b.Type == "tool_result"
	}
	if isList && hasResult {
		for _, b := range blocks {
			if b.Type != "tool_result" {
				continue
			}
			var body string
			if json.Unmarshal(b.Content, &body) != nil {
				body = string(b.Content)
			}
			if b.IsError && hookErrRe.MatchString(head(body, 600)) {
				if err := r.event(tx, event{ts: ts, kind: "hook_error", key: "tx:hook:" + b.ToolUseID, session: sid}); err != nil {
					return err
				}
			}
			for _, cm := range commitOutRe.FindAllStringSubmatch(head(body, 2000), -1) {
				if err := r.event(tx, event{ts: ts, kind: "commit_made", key: "tx:commit:" + o.UUID + ":" + cm[2],
					session: sid, refs: map[string][]string{"sha": {cm[2]}, "branch": {truncate(cm[1], 100)}}}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if sub || o.IsSidechain || o.IsMeta || o.IsCompactSummary {
		return nil
	}
	var text string
	if json.Unmarshal(m.Content, &text) != nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		if len(parts) == 0 {
			return nil
		}
		text = strings.Join(parts, "\n")
	}
	if strings.HasPrefix(text, "[Request interrupted") {
		return r.event(tx, event{ts: ts, kind: "interrupt", key: "tx:" + o.UUID, session: sid})
	}
	var origin struct {
		Kind string `json:"kind"`
	}
	actor := ""
	if json.Unmarshal(o.Origin, &origin) == nil {
		actor = origin.Kind
	}
	if actor == "" {
		var turn string
		if json.Unmarshal(o.TurnOrigin, &turn) == nil {
			actor = turn
		}
	}
	if actor == "" {
		actor = "unknown"
	}
	if err := r.event(tx, event{ts: ts, kind: "prompt", key: "tx:" + o.UUID, session: sid, actor: truncate(actor, 30)}); err != nil {
		return err
	}
	if tag := parseTag(text); tag != nil && ts != "" {
		for k, v := range tag {
			tag[k] = r.text(v) // the checks allow slugs, and a slug can look like a key
		}
		_, err := tx.Exec("insert or ignore into assignment (session, item, role, account, project, parent, from_ts,"+
			" source) values (?,?,?,?,?,?,?,'launch')", sid, nullable(tag["item"]), tag["role"], tag["account"],
			tag["project"], nullable(tag["parent"]), ts)
		return err
	}
	return nil
}

func upsertRequest(tx *sql.Tx, req, sid, qsrc, path string, a *reqAgg) error {
	if _, err := tx.Exec("insert into request (request_id, session, ts_first, ts_last, model, query_source, tok_in,"+
		" tok_out, tok_cache_read, tok_cache_write, tok_cw_1h, tok_cw_5m, transcript_path, line_uuid)"+
		" values (?,?,?,?,?,?,?,?,?,?,?,?,?,?) on conflict(request_id) do update set"+
		" ts_first=coalesce(min(request.ts_first, excluded.ts_first), request.ts_first, excluded.ts_first),"+
		" ts_last=coalesce(max(request.ts_last, excluded.ts_last), request.ts_last, excluded.ts_last),"+
		" tok_in=max(tok_in, excluded.tok_in), tok_out=max(tok_out, excluded.tok_out),"+
		" tok_cache_read=max(tok_cache_read, excluded.tok_cache_read),"+
		" tok_cache_write=max(tok_cache_write, excluded.tok_cache_write),"+
		" tok_cw_1h=max(tok_cw_1h, excluded.tok_cw_1h), tok_cw_5m=max(tok_cw_5m, excluded.tok_cw_5m),"+
		" model=coalesce(nullif(request.model, ''), excluded.model)",
		req, sid, nullable(a.first), nullable(a.last), a.model, qsrc, a.in, a.out, a.cr, a.cw, a.cw1h, a.cw5m, path,
		nullable(a.uuid)); err != nil {
		return err
	}
	var model string
	var in, out, cr, cw, c1, c5 int64
	if err := tx.QueryRow("select coalesce(model, ''), tok_in, tok_out, tok_cache_read, tok_cache_write, tok_cw_1h, tok_cw_5m"+
		" from request where request_id=?", req).Scan(&model, &in, &out, &cr, &cw, &c1, &c5); err != nil {
		return err
	}
	var cost any
	if usd, ok := ListCost(model, in, cr, cw, c1, c5, out); ok {
		cost = usd
	}
	_, err := tx.Exec("update request set cost_list_usd=? where request_id=?", cost, req)
	return err
}

// rollUp recomputes one session's assignments, attribution, counters and event projects.
func (r *runner) rollUp(tx *sql.Tx, sid string) error {
	rows, err := tx.Query("select rowid, from_ts from assignment where session=? order by from_ts", sid)
	if err != nil {
		return err
	}
	type asg struct {
		id   int64
		from string
	}
	var as []asg
	for rows.Next() {
		var a asg
		if err := rows.Scan(&a.id, &a.from); err != nil {
			rows.Close()
			return err
		}
		as = append(as, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, a := range as {
		source, to := "switch", any(nil)
		if i == 0 {
			source = "launch"
		}
		if i+1 < len(as) {
			to = as[i+1].from
		}
		if _, err := tx.Exec("update assignment set source=?, to_ts=? where rowid=?", source, to, a.id); err != nil {
			return err
		}
	}
	var cwd, title sql.NullString
	switch err := tx.QueryRow("select cwd, title from session where id=?", sid).Scan(&cwd, &title); err {
	case nil:
	case sql.ErrNoRows:
		return nil
	default:
		return err
	}
	if cwd.Valid {
		// The first look at the session's folder is the one recorded: the worktree may be gone by recordWorktrees. A
		// look kept from a transaction that rolled back is written again here, and recordWorktrees reuses it.
		w := r.worktrees[sid]
		if w == nil {
			w = &store.Worktree{}
			w.Path, w.Main = worktreeOf(cwd.String)
			r.worktrees[sid] = w
		}
		if _, err := tx.Exec("insert or ignore into session_worktree (session, path, main) values (?, ?, ?)", sid, w.Path, w.Main); err != nil {
			return err
		}
	}
	filed, titleRole, byTitle := r.cfg.filing(cwd.String, title.String, r.worktrees[sid])
	var attrib, account, project, role string
	var parent, item sql.NullString
	err = tx.QueryRow("select account, project, role, parent, item from assignment where session=?"+
		" order by from_ts desc limit 1", sid).Scan(&account, &project, &role, &parent, &item)
	switch {
	case err == nil:
		attrib = "registered"
	case err == sql.ErrNoRows:
		attrib, account, project, role = "unknown", "unknown", filed, titleRole
		switch {
		case byTitle:
			attrib = "title"
		case filed != "":
			attrib = "cwd"
		}
	default:
		return err
	}
	counts := map[string]int{}
	crows, err := tx.Query("select kind || ':' || coalesce(actor, ''), count(*) from event where session=? group by 1", sid)
	if err != nil {
		return err
	}
	for crows.Next() {
		var k string
		var n int
		if err := crows.Scan(&k, &n); err != nil {
			crows.Close()
			return err
		}
		counts[k] = n
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return err
	}
	var modelMain sql.NullString
	var peak sql.NullInt64
	if err := tx.QueryRow("select (select model from request where session=?1 and query_source='main' group by model"+
		" order by count(*) desc limit 1), (select max(tok_in + tok_cache_read + tok_cache_write) from request"+
		" where session=?1 and query_source='main')", sid).Scan(&modelMain, &peak); err != nil {
		return err
	}
	if _, err := tx.Exec("update session set attrib_source=?, account=?, project=?, role=?, parent_id=?, item=?,"+
		" human_prompts=?, peer_prompts=?, interrupts=?, compactions=?, hook_errors=?, model_main=?, peak_ctx=?"+
		" where id=?", attrib, account, nullable(project), role, parent, item, counts["prompt:human"],
		counts["prompt:peer"], counts["interrupt:"], counts["compaction:"], counts["hook_error:"], modelMain, peak,
		sid); err != nil {
		return err
	}
	// Each event keeps the project of the assignment that was active at its time; before the first tag, the
	// project the session is filed by (its title's or its folder's).
	_, err = tx.Exec("update event set project=coalesce((select a.project from assignment a where a.session=event.session"+
		" and a.from_ts <= event.ts order by a.from_ts desc limit 1), ?) where session=?", nullable(filed), sid)
	return err
}

// measuredAccount sets each session's account from the newest statusline line seen for it, when there is one, as
// quota.LineAccount reads it: its rate limits, or its session's under the same login. What the statusline saw wins over a tag
// (the tag's account stays on the assignment, where the guard compares the two). It runs after rollUp, which resets
// the account.
func measuredAccount(tx *sql.Tx) error {
	sessionMax, err := quota.SessionMaxLogins(tx)
	if err != nil {
		return err
	}
	rows, err := tx.Query("select s.id, a.rl, coalesce(a.login, '') from session s" +
		" join account_seen a on a.rowid = (select rowid from account_seen where session = s.id order by ts desc," +
		" rowid desc limit 1)")
	if err != nil {
		return err
	}
	set := map[string]string{}
	for rows.Next() {
		var id, login string
		var rl bool
		if err := rows.Scan(&id, &rl, &login); err != nil {
			rows.Close()
			return err
		}
		set[id] = quota.LineAccount(login, rl, sessionMax[id])
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, a := range set {
		if _, err := tx.Exec("update session set account = ? where id = ?", a, id); err != nil {
			return err
		}
	}
	return nil
}

func head(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// targetFolderExists reports whether the folder a link points into is still there (only the file is gone).
func targetFolderExists(link string) bool {
	t, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(t) {
		t = filepath.Join(filepath.Dir(link), t)
	}
	fi, err := os.Stat(filepath.Dir(t))
	return err == nil && fi.IsDir()
}
