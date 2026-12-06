package quota

import (
	"database/sql"
	"time"
)

// Request is one request as the quota report files it: its project ("" when none), time, tokens (input, output, cache
// reads and cache writes together), context (the prompt: fresh input + cache read + cache write) and list price (nil
// when its model has none).
type Request struct {
	Project string
	At      time.Time
	Tokens  int64
	Ctx     int64
	USD     *float64
}

// Requests calls fn once per request, in no set order, with the project the quota report files it under at its time
// (the session's launch-tag assignment, else its folder's project).
func Requests(db Querier, p Projects, fn func(Request)) error {
	ss, _, _, err := sessions(db, p)
	if err != nil {
		return err
	}
	rows, err := db.Query("select session, coalesce(ts_last, ts_first), tok_in + tok_out + tok_cache_read + tok_cache_write," +
		" tok_in + tok_cache_read + tok_cache_write, cost_list_usd from request where coalesce(ts_last, ts_first) is not null")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, ts string
		var r Request
		var usd sql.NullFloat64
		if err := rows.Scan(&sid, &ts, &r.Tokens, &r.Ctx, &usd); err != nil {
			return err
		}
		if r.At, err = parseTS(ts); err != nil {
			return err
		}
		if s := ss[sid]; s != nil {
			r.Project = s.project(r.At)
		}
		if usd.Valid {
			r.USD = &usd.Float64
		}
		fn(r)
	}
	return rows.Err()
}

// Tokens is Requests giving only the project, time and tokens of each request.
func Tokens(db Querier, p Projects, fn func(project string, at time.Time, tokens int64)) error {
	return Requests(db, p, func(r Request) { fn(r.Project, r.At, r.Tokens) })
}
