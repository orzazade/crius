package ingest

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	"github.com/orzazade/crius/internal/goal"
)

// B7, small fresh sessions (owner plan, phase 1 item 3): about 80% of recorded spend was on calls carrying more than
// 100K tokens of context. A lead or builder whose context passes CtxAlertAt is told once, on its own bus, to write its
// 1-page handoff and ask Crius to restart it.
const (
	CtxAlertAt = 120000
	// ctxLive: only a session whose newest main request is this recent is told (ingest runs every 10 minutes), so the
	// first run after this check ships does not tell every old session.
	ctxLive = 30 * time.Minute
)

// contextAlerts queues one ALERT per session per crossing: the key holds the session and its compactions before its
// newest request, so a session stays told while its context stays high, and passing the line again after a compaction
// is a new crossing. Crius itself (crius:lead) is left out: it restarts by its own brief, not by asking itself.
func (r *runner) contextAlerts() {
	since := clock().Add(-ctxLive).UTC().Format(time.RFC3339Nano)
	rows, err := r.db.Query(`select s.id, s.project, s.role, q.ts_first, q.ctx,
		(select count(*) from event e where e.session = s.id and e.kind = 'compaction' and julianday(e.ts) <= julianday(q.ts_first))
		from session s join (select session, ts_first, ctx from (select session, ts_first,
			tok_in + tok_cache_read + tok_cache_write as ctx,
			row_number() over (partition by session order by julianday(ts_first) desc, request_id desc) as n
			from request where query_source = 'main' and julianday(ts_first) >= julianday(?)) where n = 1) q on q.session = s.id
		where s.role <> 'unknown' and s.project is not null and q.ctx > ?`, since, CtxAlertAt)
	if err != nil {
		r.warn(true, "context alerts: %v", err)
		return
	}
	type hit struct {
		sid, project, role, ts string
		ctx, compactions       int64
	}
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.sid, &h.project, &h.role, &h.ts, &h.ctx, &h.compactions); err != nil {
			rows.Close()
			r.warn(true, "context alerts: %v", err)
			return
		}
		hits = append(hits, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.warn(true, "context alerts: %v", err)
		return
	}
	for _, h := range hits {
		if !r.cfg.known(h.project) || h.project == "crius" && h.role == "lead" {
			continue
		}
		short := h.sid
		if len(short) > 8 {
			short = short[:8]
		}
		text := fmt.Sprintf("context %dK: write your 1-page handoff (%s) and ask Crius to restart you (session %s)",
			h.ctx/1000, r.handoffNote(h.project, h.role), short)
		key := fmt.Sprintf("ctx%dk:%s:%d", CtxAlertAt/1000, h.sid, h.compactions)
		if err := r.inTx(func(tx *sql.Tx) error {
			return r.queueLine(tx, key, "ALERT", h.project, h.project+":"+h.role, text)
		}); err != nil {
			r.warn(true, "context alerts: %v", err)
		}
	}
}

// handoffNote names the status file of project:role (RULES 3.1, projects.toml leads) and whether it holds its handoff.
func (r *runner) handoffNote(project, role string) string {
	for _, p := range r.cfg.projects {
		if p.slug != project {
			continue
		}
		l, ok := p.leads[role]
		if !ok {
			break
		}
		where, b, err := l.StatusFile, []byte(nil), error(nil)
		if l.Repo == "" {
			b, err = os.ReadFile(l.StatusFile)
		} else {
			where = "git:" + l.Repo + "#" + l.StatusFile
			b, err = GitStatus(l)
		}
		if err != nil {
			return fmt.Sprintf("%s; status file unreadable: %v", where, err)
		}
		return where + "; " + goal.Handoff(string(b))
	}
	return fmt.Sprintf("no status file for %s:%s in projects.toml", project, role)
}
