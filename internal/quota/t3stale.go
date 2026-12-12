package quota

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/store"
)

// T3 threads have no statusline: their samples are the rate_limit_events T3 logs, and T3 logs one only now and then
// (12-05: none from 21:27 to 22:29 while max1's threads worked, so "newest current-epoch sample 21:27" woke Crius at 22:28
// for nothing). A login whose unmeasured requests all come from T3 sessions is therefore not judged by the age of its
// newest sample. It is stale when the T3 reader is not measuring:
//   - a rate_limit_event of one of its open T3 sessions was read after its newest sample and not filed (skipped or bad);
//   - or an open T3 session on it ran requests for Gap or longer with no event of its own read, and no T3 session of the
//     login had an event read since that session's first request (the reader reads nothing).
//
// Only seven-day events count: one of another window measures no weekly share, so it neither alerts nor shows the reader
// reads. Statusline sessions keep the age rule.
// Known gap (review of bd19163, P2): a reader that stops reading while threads that already had an event keep working is
// told only by the next new thread. No silence limit can tell it: T3 went 5 to 8 h with no event on a login whose threads
// worked (11-22 to 12-03 store), so a limit short enough to matter would alert in normal running.

// Outcomes of a read event (t3_read) that are not a failure to file.
const (
	T3Filed       = "filed"
	T3OtherWindow = "other window" // an event of another window: no weekly share to file
)

// IsT3Entry says whether a Stale entry is of the T3 rule (the T3 reader, not a statusline sampler).
func IsT3Entry(entry string) bool { return strings.Contains(entry, t3Entry) }

// t3Entry marks a Stale entry of the T3 rule, so StaleText says what is wrong.
const t3Entry = ": T3 "

// t3Sess is a T3 session: its login by its crius-hook record ("" when none is known), the events read for it by time,
// and its requests.
type t3Sess struct {
	login       string
	reads       []t3Read
	first, last time.Time
	project     string
}

type t3Read struct {
	ts      time.Time
	outcome string
}

func (r t3Read) filed() bool { return r.outcome == T3Filed }

// loadT3 reads the T3 sessions: each session with an event read or a T3 crius-hook record.
func loadT3(db Querier, ss map[string]*sess) (map[string]*t3Sess, error) {
	out := map[string]*t3Sess{}
	get := func(id string) *t3Sess {
		if out[id] == nil {
			out[id] = &t3Sess{}
			if s := ss[id]; s != nil {
				out[id].first, out[id].last, out[id].project = s.first, s.last, s.project(s.last)
			}
		}
		return out[id]
	}
	rows, err := db.Query("select session, ts, outcome from t3_read order by ts")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, ts string
		var r t3Read
		if err := rows.Scan(&id, &ts, &r.outcome); err != nil {
			rows.Close()
			return nil, err
		}
		if r.ts, err = parseTS(ts); err != nil {
			rows.Close()
			return nil, err
		}
		s := get(id)
		if r.outcome == T3OtherWindow {
			continue // the session is a T3 one all the same
		}
		s.reads = append(s.reads, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if rows, err = db.Query("select session, login from t3_session"); err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, login string
		if err := rows.Scan(&id, &login); err != nil {
			return nil, err
		}
		get(id).login = login
	}
	return out, rows.Err()
}

// onlyT3 says whether every session with a request on login l more than Gap after last (unmeasured) is a T3 session.
func (rep *Report) onlyT3(l string, last time.Time) bool {
	n := 0
	for sid, t := range rep.maxSess[l] {
		if t.Sub(last) <= Gap {
			continue
		}
		if rep.t3[sid] == nil {
			return false
		}
		n++
	}
	return n > 0
}

// t3Stale adds the Stale entries of the T3 rule (top of file) for every login not judged by the age rule. began is each
// login's week start, newest its newest sample of the current window.
func (rep *Report) t3Stale(newest, began map[string]time.Time, judged map[string]bool) {
	on := map[string]map[string]*t3Sess{} // per login: its open T3 sessions
	add := func(l, sid string, s *t3Sess) {
		if l == "" || rep.Now.Sub(s.last) > Gap || s.last.Before(began[l]) {
			return
		}
		if on[l] == nil {
			on[l] = map[string]*t3Sess{}
		}
		on[l][sid] = s
	}
	for sid, s := range rep.t3 {
		add(s.login, sid, s)
	}
	for l, by := range rep.maxSess {
		for sid := range by {
			if s := rep.t3[sid]; s != nil {
				add(l, sid, s)
			}
		}
	}
	logins := make([]string, 0, len(on))
	measured, covered := measuredNewest(rep.byLogin, rep.Now), map[string]bool{}
	for l := range on {
		var last time.Time // the newest request of the login's open T3 sessions
		for _, s := range on[l] {
			if s.last.After(last) {
				last = s.last
			}
		}
		// A measurement of the login (the usage read, any source) within Gap of that request measured it: a quiet reader
		// is then no blind guard (12-07 05:09). Events read and not filed still say the reader is broken.
		if m, ok := measured[l]; ok && last.Sub(m) <= Gap {
			covered[l] = true
		}
		if !judged[l] {
			logins = append(logins, l)
		}
	}
	sort.Strings(logins)
	for _, l := range logins {
		ids := make([]string, 0, len(on[l]))
		for sid := range on[l] {
			ids = append(ids, sid)
		}
		sort.Strings(ids)
		name := "max account " + rep.as.Name(l)
		entry := ""
		// An unfiled event counts after the newest sample, and never from before the login's week (a skip of last week
		// would alert from each reset until the first filed event; review of bd19163).
		since := rep.Now.Add(-week)
		for _, t := range []time.Time{newest[l], began[l]} {
			if t.After(since) {
				since = t
			}
		}
		var unfiled *t3Read
		for _, sid := range ids {
			for i, r := range on[l][sid].reads {
				if !r.filed() && r.ts.After(since) && (unfiled == nil || r.ts.After(unfiled.ts)) {
					unfiled = &on[l][sid].reads[i]
				}
			}
		}
		if unfiled != nil {
			at := "none"
			if !newest[l].IsZero() {
				at = when(newest[l])
			}
			entry = name + t3Entry + "rate_limit_events read after the newest sample " + at + " not filed (" + clip(unfiled.outcome, 60) + ")"
		} else {
			var quiet *t3Sess // the earliest open session with no event read that ran Gap or longer
			for _, sid := range ids {
				if s := on[l][sid]; len(s.reads) == 0 && !s.first.IsZero() && s.last.Sub(s.first) >= Gap &&
					(quiet == nil || s.first.Before(quiet.first)) {
					quiet = s
				}
			}
			if quiet == nil || covered[l] || readSince(on[l], quiet.first) {
				continue
			}
			entry = name + t3Entry + "sessions ran from " + when(quiet.first) + " with no seven-day rate_limit_event read"
		}
		rep.Stale = append(rep.Stale, entry)
		projects := []string{}
		seen := map[string]bool{}
		for _, sid := range ids {
			if p := on[l][sid].project; !seen[p] {
				seen[p] = true
				if p == "" {
					p = "unknown"
				}
				projects = append(projects, p)
			}
		}
		sort.Strings(projects)
		if rep.StaleProjects == nil {
			rep.StaleProjects = map[string][]string{}
		}
		rep.StaleProjects[entry] = projects
	}
}

// readSince says whether any of the sessions had an event read at or after t.
func readSince(by map[string]*t3Sess, t time.Time) bool {
	for _, s := range by {
		for _, r := range s.reads {
			if !r.ts.Before(t) {
				return true
			}
		}
	}
	return false
}

// T3Lines are the T3 samples of the store in home as spool lines, for a reader of the spools alone (the week watch,
// wakewatch.Signins): T3 threads have no statusline, so their samples are only in the store (12-06 00:06: max1 read "last
// measured 27h ago" while a T3 sample 3 min old had it at 78%). The usage-endpoint readings ingest files every 10 min
// (UsageKind) are in it too, so the week watch reads what the digest reads (12-12 12:14: "last measured 6h ago" while
// a usage reading 4 min old had max1 at 53%). Samples of the last eight days; none when home has no store yet.
func T3Lines(home string, now time.Time) ([]Line, error) {
	if _, err := os.Stat(filepath.Join(home, "state", "record.db")); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	// Read-only: a reader never writes the schema or migrates the store outside ingest's lock (review of 0914d78).
	db, err := sql.Open("sqlite", store.URI(filepath.Join(home, "state", "record.db"), "mode=ro&_pragma=busy_timeout(30000)"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query("select ts, login, seven_day_pct, epoch, coalesce(responded, 0), sample_kind from quota"+
		" left join quota_response using (source_key) where sample_kind in ('t3', '"+UsageKind+"') and login is not null and"+
		" seven_day_pct is not null and epoch is not null and ts >= ? order by ts", now.Add(-8*24*time.Hour).UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Line
	for rows.Next() {
		var l Line
		var seven float64
		var reset int64
		var kind string
		var responded bool
		if err := rows.Scan(&l.TS, &l.Login, &seven, &reset, &responded, &kind); err != nil {
			return nil, err
		}
		l.Kind, l.RL, l.SevenPct, l.SevenReset, l.Responded = kind, true, &seven, &reset, &responded
		out = append(out, l)
	}
	return out, rows.Err()
}

// NewestRequests gives each login's newest request since since, from the store in home (read-only): a request counts for
// a login its session's T3 record (t3_session) or its statusline or T3 lines (account_seen) name; one no record names
// is under "". The week watch reads it to tell a login nothing ran on since its reset (12-06 00:14:
// max3 read "no sample since" with no request on it). None when home has no store yet (nil: no claim can be made).
func NewestRequests(home string, since time.Time) (map[string]time.Time, error) {
	if _, err := os.Stat(filepath.Join(home, "state", "record.db")); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	db, err := sql.Open("sqlite", store.URI(filepath.Join(home, "state", "record.db"), "mode=ro&_pragma=busy_timeout(30000)"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	// A request whose session no record names a login of is filed under "" (review of 92e2681: a daemon on a shared transcript
	// folder may run on any login). Times compare as text: the bound keeps the store's millisecond form.
	// Each request counts for every login a record of its session names (review of 8f6b3af: a thread moved between logins).
	rows, err := db.Query("select coalesce(n.login, ''), max(coalesce(r.ts_last, r.ts_first)) from request r left join"+
		" (select session, login from t3_session union select session, login from account_seen where login is not null and"+
		" login != '') n on n.session = r.session where coalesce(r.ts_last, r.ts_first) >= ? group by 1",
		since.UTC().Format("2006-01-02T15:04:05.000Z"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var l, ts string
		if err := rows.Scan(&l, &ts); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return nil, err
		}
		out[l] = t
	}
	return out, rows.Err()
}
