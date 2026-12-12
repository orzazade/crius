package cli

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/store"
)

// hostCost is the digest's "crius-host cost (last 24 h)" section (owner 12-12: what background work costs): per routine
// of the crius-host journal, the steps created in the last 24 h, the model sessions they started (attempt >= 1), done
// and failed; then each Max account's 7-day share over the same 24 h. A journal it cannot read is a loud line and the
// error, never an empty section that reads as zero cost.
func hostCost(journal string, changes []quota.SevenChange, now time.Time) (string, error) {
	var b strings.Builder
	b.WriteString("## crius-host cost (last 24 h)\n\n")
	rows, err := hostSteps(journal, now.Add(-24*time.Hour))
	if err != nil {
		fmt.Fprintf(&b, "cannot read crius-host journal: %v\n", err)
		return b.String(), err
	}
	if len(rows) == 0 {
		b.WriteString("No crius-host steps in the last 24 h.\n")
	}
	for _, r := range rows {
		b.WriteString(r + "\n")
	}
	b.WriteString("\nQuota over the same 24 h, per Max account, not per routine (accounts are shared by every routine and session):\n")
	if len(changes) == 0 {
		b.WriteString("- no Max account reading\n")
	}
	at := func(t time.Time) string { return t.In(now.Location()).Format("01-02 15:04") }
	for _, c := range changes {
		switch {
		case c.NowAt.Before(now.Add(-24 * time.Hour)):
			fmt.Fprintf(&b, "- %s: no reading in the last 24 h (newest 7d %.0f%% at %s)\n", c.Name, c.Now, at(c.NowAt))
		case c.Reset:
			fmt.Fprintf(&b, "- %s: window reset in between (7d %.0f%% at %s, %.0f%% at %s)\n", c.Name, c.Then, at(c.ThenAt), c.Now, at(c.NowAt))
		default:
			fmt.Fprintf(&b, "- %s: %+.0f points (7d %.0f%% at %s, %.0f%% at %s)\n", c.Name, c.Now-c.Then, c.Then, at(c.ThenAt), c.Now, at(c.NowAt))
		}
	}
	return b.String(), nil
}

// hostSteps reads the journal read-only: one line per team/routine (team/manual for steps of no routine).
func hostSteps(path string, since time.Time) ([]string, error) {
	if _, err := os.Stat(path); err != nil { // read-only never creates it, but say plainly that it is missing
		return nil, err
	}
	db, err := sql.Open("sqlite", store.URI(path, "mode=ro&_pragma=busy_timeout(30000)"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rs, err := db.Query(`select s.team, case when s.routine_id is null then 'manual' else coalesce(r.name, 'routine ' || s.routine_id) end as name,
		count(*), sum(s.attempt >= 1), sum(s.state = 'done'), sum(s.state = 'failed')
		from step s left join routine r on r.id = s.routine_id where s.created_at >= ? group by 1, 2 order by 1, 2`, since.Unix())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var team, name string
		var steps, sessions, done, failed int
		if err := rs.Scan(&team, &name, &steps, &sessions, &done, &failed); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, fmt.Sprintf("- %s/%s: %d steps, %d model sessions, %d done, %d failed", team, name, steps, sessions, done, failed))
	}
	if err := rs.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}
