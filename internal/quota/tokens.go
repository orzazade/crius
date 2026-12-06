package quota

import "time"

// Tokens calls fn once per request, in no set order, with the project the quota report files it under at its time (the
// session's launch-tag assignment, else its folder's project; "" when neither names one), the request's time and its
// tokens: input, output, cache reads and cache writes together.
func Tokens(db Querier, p Projects, fn func(project string, at time.Time, tokens int64)) error {
	ss, _, _, err := sessions(db, p)
	if err != nil {
		return err
	}
	rows, err := db.Query("select session, coalesce(ts_last, ts_first), tok_in + tok_out + tok_cache_read + tok_cache_write" +
		" from request where coalesce(ts_last, ts_first) is not null")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sid, ts string
		var n int64
		if err := rows.Scan(&sid, &ts, &n); err != nil {
			return err
		}
		t, err := parseTS(ts)
		if err != nil {
			return err
		}
		project := ""
		if s := ss[sid]; s != nil {
			project = s.project(t)
		}
		fn(project, t, n)
	}
	return rows.Err()
}
