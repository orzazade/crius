package quota

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/store"
)

// Gap: a sample this far from a request (both sides) leaves the request unmeasured, and a request this long after the
// newest sample makes the quota stale (design §5, M2; live 11-07 20:27: an idle session with no sample is not stale).
const Gap = 45 * time.Minute

const week = 7 * 24 * time.Hour

type Share struct {
	Project string
	USD     float64
}

// Violation is a session billed to the enterprise account that is not an Appxite project (S1), a session on it
// with no known project, or a launch tag the statusline contradicts.
type Violation struct {
	Session, Project, Kind, Source string    // Kind: s1, unmapped, mismatch
	Ended                          time.Time // the session's last request when it is over Gap ago; zero while open
}

type Report struct {
	Now     time.Time
	Status  string   // complete or partial (design §4)
	Reasons []string // why partial: no sample, stale personas, epoch ended, unknown account, unpriced
	Stale   []string // personas or logins whose newest request came over Gap after their newest statusline line, with that line
	// StaleProjects: the projects whose open sessions run on the login a Stale entry names; none for a persona entry,
	// which covers every project of the persona. A project's guard is blind only for its own accounts (Crius 10-29).
	StaleProjects map[string][]string
	// StaleAt: the time of the newest line a Stale entry names, absent when it has none, so a guard can say its age.
	StaleAt map[string]time.Time
	// SpentAt: the newest request of the week that may have spent the login this view reads (Account), or any login in
	// the whole report: one on that login, or one whose login neither its line nor its organization names. spentBy and
	// spentAny hold it per login and for every login, for Account.
	SpentAt    time.Time
	spentBy    map[string]time.Time
	spentAny   time.Time
	LastSample time.Time
	// newestMax and maxBy: each Max login's newest request, and per project; as names the logins; personaStale: a persona
	// had no line (loginStale then judges no login). WithLines judges the logins again from them.
	newestMax    map[string]time.Time
	maxBy        map[string]map[string]time.Time
	as           *Accounts
	personaStale bool
	// maxSess: per login, per session, its newest Max request; t3: the T3 sessions (t3_read, t3_session), for loginStale.
	maxSess  map[string]map[string]time.Time
	t3       map[string]*t3Sess
	LastKind string
	// SevenAt and FiveAt: the newest measurement showing SevenPct and FivePct. A share only rises within its window,
	// so a lower reading is an older one; a measurement is a line that came with a response (one from before that
	// mark: not a heartbeat, which repeats a session's last values).
	SevenAt, FiveAt    time.Time
	FiveKnown          bool      // a 5h window was sampled this epoch; FivePct 0 with it means the window has reset
	Reset, FiveReset   time.Time // seven-day epoch end; zero when unknown or already past
	Ended              time.Time // the newest sample's epoch end when it is already past (no sample since)
	SevenPct, FivePct  float64
	Day                int     // day of the epoch, 1..7
	Passed             float64 // share of the epoch's time passed, 0..1
	MaxUSD, Uncovered  float64 // list $ on the Max account in the epoch, and the part with no sample within Gap
	UnknownUSD         float64 // list $ of sessions whose account is not known
	UnknownSessions    int
	AvgPerDay          float64 // seven-day share used per day over the last 7 days of samples; 0 without 7 days
	Unpriced           int     // requests in the window with no list price (not in any $ above)
	Shares             []Share // Max list $ by project, largest first
	EntWeek, EntToday  []Share
	EntWeekUSD, EntDay float64
	Violations         []Violation
	EntUsage           *EntUsage            // set by the `quota` command (a live read), not by Build
	Accounts           []AcctUse            // each login measured, listed rows by name first, then unlisted logins by hash
	byLogin            map[string][]sample  // each login's store samples, for WithLines
	filed              map[string]time.Time // per other machine: its newest row in the store, so WithHosts adds only later lines
}

// Querier is a *sql.DB or a *sql.Tx.
type Querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// Projects is what the report needs from projects.toml.
type Projects struct {
	EnterpriseOK map[string]bool                                   // projects that may run on the enterprise account
	ForCwd       func(cwd string, recorded *store.Worktree) string // the project of a folder, "" when none
	Accounts     *Accounts                                         // names each login; nil: logins go by hash
}

type obs struct {
	ts    time.Time
	max   bool   // measured on a Max account (LineAccount): its rate limits, or its session's under the same login
	login string // "" on a line from before the field or from a folder with no login
	rl    bool   // the line had rate limits
}

// orgLine is a transcript line naming the session's organization, with the account and the login learned for it ("" when none).
type orgLine struct {
	ts                  time.Time
	org, account, login string
}

type asg struct {
	from, to         time.Time // to is zero while the assignment is open
	project, account string
}

// sess holds what decides a session's account and project at a given time: the statusline lines (obs), the
// launch-tag assignments (asg) and the organization lines (orgs), all sorted by time.
type sess struct {
	persona, cwdProject string
	first, last         time.Time // the session's first and last request
	obs                 []obs
	asg                 []asg
	orgs                []orgLine
}

// Grace: a statusline line is written just after the response it describes, so it applies from this much earlier.
const Grace = 2 * time.Minute

func (s *sess) assignment(t time.Time) *asg {
	for i := len(s.asg) - 1; i >= 0; i-- {
		if a := &s.asg[i]; !a.from.After(t) && (a.to.IsZero() || t.Before(a.to)) {
			return a
		}
	}
	return nil
}

func (s *sess) project(t time.Time) string {
	if a := s.assignment(t); a != nil {
		return a.project
	}
	return s.cwdProject
}

// org is the session's organization line at t: the newest by then, else the first when it comes within Grace
// (it is written with the first prompt); nil when the transcript names none by then. A resumed session can name it
// days after its first requests: those do not take it.
func (s *sess) org(t time.Time) *orgLine {
	if len(s.orgs) == 0 || t.Before(s.orgs[0].ts.Add(-Grace)) {
		return nil
	}
	o := &s.orgs[0]
	for i := range s.orgs {
		if s.orgs[i].ts.After(t) {
			break
		}
		o = &s.orgs[i]
	}
	return o
}

// account at t: the statusline's newest line by then (a session's first line comes with its first response, so
// earlier requests take it too), else the account learned for its organization (measured, so it outranks a tag),
// else the launch tag active then, else unknown.
func (s *sess) account(t time.Time) string {
	if o := s.line(t); o != nil {
		if o.max {
			return "max"
		}
		return "enterprise"
	}
	if o := s.org(t); o != nil && o.account != "" {
		return o.account
	}
	if a := s.assignment(t); a != nil && a.account != "unknown" {
		return a.account
	}
	return "unknown"
}

// line is the session's statusline line at t: the newest by then, else its first; nil when it has none.
func (s *sess) line(t time.Time) *obs {
	if len(s.obs) == 0 {
		return nil
	}
	o := &s.obs[0]
	for i := range s.obs {
		if s.obs[i].ts.Add(-Grace).After(t) {
			break
		}
		o = &s.obs[i]
	}
	return o
}

// login at t: the login its statusline line then names, "" when none does.
func (s *sess) login(t time.Time) string {
	if o := s.line(t); o != nil {
		return o.login
	}
	return ""
}

// around gives the Max login both the newest line before t, within Gap, and the first one from t on name; "" when they differ.
func (s *sess) around(t time.Time) string {
	i := sort.Search(len(s.obs), func(i int) bool { return !s.obs[i].ts.Before(t) })
	if i == 0 || i == len(s.obs) {
		return ""
	}
	a, b := s.obs[i-1], s.obs[i]
	if !a.max || !b.max || a.login != b.login || t.Sub(a.ts) > Gap {
		return ""
	}
	return a.login
}

// spender gives the login a request at t spent: its line's, else its organization's; "" when neither names one.
func (s *sess) spender(t time.Time) string {
	if l := s.login(t); l != "" {
		return l
	}
	if o := s.org(t); o != nil {
		return o.login
	}
	return ""
}

// guard lists the session's violations: every stretch billed to the enterprise account (by a statusline line
// until the next Max line, by an enterprise organization when no statusline line exists, or by an enterprise launch
// tag) is checked against each project active in it, and a tag
// that a statusline line contradicts is a mismatch.
func (s *sess) guard(id string, ok rules) []Violation {
	var vs []Violation
	seen := map[string]bool{}
	// A stretch still open runs to the session's last request, judged by the rules of that time: only a request bills,
	// and an idle tab's statusline writes heartbeat lines (review r2 of 8b1e3ae P2). With no request, its last line.
	end := s.last
	if end.IsZero() {
		if n := len(s.obs); n > 0 {
			end = s.obs[n-1].ts
		}
		if n := len(s.orgs); n > 0 && s.orgs[n-1].ts.After(end) {
			end = s.orgs[n-1].ts
		}
	}
	// check judges project over [from, to]: to is cut at the session's end, and a session with no known end is judged
	// at from alone, so a stretch is never judged by a rule set after the session's last sign of life (review of 9c5bd4a)
	check := func(project, via string, from, to time.Time) {
		if !end.IsZero() && from.After(end) {
			return // a stretch after the last request (heartbeat lines) bills nothing
		}
		if to.IsZero() || !end.IsZero() && to.After(end) {
			to = end
		}
		if to.IsZero() || to.Before(from) {
			to = from
		}
		v := Violation{Session: id, Project: project, Kind: "s1", Source: via}
		switch {
		case project == "":
			v.Kind = "unmapped"
		case ok.okDuring(project, from, to):
			return
		}
		if k := v.Kind + project + via; !seen[k] {
			seen[k] = true
			vs = append(vs, v)
		}
	}
	// until gives where the project of the session at from stops: its tag's end or the next tag's start, before to.
	until := func(from, to time.Time) time.Time {
		if a := s.assignment(from); a != nil && !a.to.IsZero() && (to.IsZero() || a.to.Before(to)) {
			to = a.to
		}
		for _, a := range s.asg {
			if a.from.After(from) && (to.IsZero() || a.from.Before(to)) {
				return a.from
			}
		}
		return to
	}
	// tagTo is the end of tag a within a stretch ending at to.
	tagTo := func(a asg, to time.Time) time.Time {
		if !a.to.IsZero() && (to.IsZero() || a.to.Before(to)) {
			return a.to
		}
		return to
	}
	// A tag is compared with the statusline at each line and at each tag's start.
	var when []time.Time
	for _, o := range s.obs {
		when = append(when, o.ts.Add(-Grace))
	}
	for _, a := range s.asg {
		if len(s.obs) > 0 {
			when = append(when, a.from)
		}
	}
	for _, t := range when {
		if a, got := s.assignment(t), s.account(t); a != nil && a.account != "unknown" && a.account != got {
			v := Violation{Session: id, Project: a.project, Kind: "mismatch", Source: "tag " + a.account + ", statusline " + got}
			if !seen["mismatch"+v.Source] {
				seen["mismatch"+v.Source] = true
				vs = append(vs, v)
			}
		}
	}
	for i, o := range s.obs {
		if o.max {
			continue
		}
		from, to := o.ts.Add(-Grace), time.Time{}
		if i == 0 && !s.first.IsZero() && s.first.Before(from) {
			from = s.first // requests before the first line take its account
		}
		for _, x := range s.obs[i+1:] {
			if x.max {
				to = x.ts.Add(-Grace)
				break
			}
		}
		check(s.project(from), "statusline", from, until(from, to))
		for _, a := range s.asg {
			if a.from.After(from) && (to.IsZero() || a.from.Before(to)) {
				check(a.project, "statusline", a.from, tagTo(a, to))
			}
		}
	}
	// With no statusline line, an organization learned as enterprise bills the stretch until one that is not.
	for i, l := range s.orgs {
		if len(s.obs) > 0 || l.account != "enterprise" || i > 0 && s.orgs[i-1].account == "enterprise" {
			continue
		}
		from, to := l.ts, time.Time{}
		if i == 0 {
			from = l.ts.Add(-Grace) // org() gives the first line to requests this much before it
		}
		for _, x := range s.orgs[i+1:] {
			if x.account != "enterprise" {
				to = x.ts
				break
			}
		}
		check(s.project(from), "organization", from, until(from, to))
		for _, a := range s.asg {
			if a.from.After(from) && (to.IsZero() || a.from.Before(to)) {
				check(a.project, "organization", a.from, tagTo(a, to))
			}
		}
	}
	for _, a := range s.asg {
		if a.account == "enterprise" {
			check(a.project, "tag", a.from, a.to)
		}
	}
	return vs
}

// sessions loads every session the transcripts or the statusline know, with its lines and assignments; lastLine
// lists the personas whose statusline has written a line; both lists the organizations the statusline measured on
// both accounts.
func sessions(db Querier, p Projects) (out map[string]*sess, lastLine map[string]time.Time, both []string, err error) {
	out, lastLine = map[string]*sess{}, map[string]time.Time{}
	// The logins each session's lines had rate limits under, from the same read as the lines (LineAccount): a second
	// query could see an ingest the first did not.
	sessionMax := map[string]map[string]bool{}
	get := func(id string) *sess {
		if out[id] == nil {
			out[id] = &sess{}
		}
		return out[id]
	}
	type load struct {
		q    string
		scan func(r *sql.Rows) error
	}
	loads := []load{
		// Each session with its worktree record in one read: an ingest committing both between two reads would leave a
		// session without its record.
		{"select s.id, coalesce(s.persona, ''), coalesce(s.cwd, ''), w.path, w.main from session s" +
			" left join session_worktree w on w.session = s.id", func(r *sql.Rows) error {
			var id, persona, cwd string
			var path, main sql.NullString
			if err := r.Scan(&id, &persona, &cwd, &path, &main); err != nil {
				return err
			}
			var recorded *store.Worktree
			if path.Valid {
				recorded = &store.Worktree{Path: path.String, Main: main.String}
			}
			s := get(id)
			s.persona, s.cwdProject = persona, p.ForCwd(cwd, recorded)
			return nil
		}},
		{"select session, coalesce(persona, ''), ts, rl, coalesce(login, '') from account_seen order by ts", func(r *sql.Rows) error {
			var id, persona, ts, login string
			var rl bool
			if err := r.Scan(&id, &persona, &ts, &rl, &login); err != nil {
				return err
			}
			t, err := parseTS(ts)
			if err != nil {
				return err
			}
			s := get(id)
			if s.persona == "" {
				s.persona = persona
			}
			if persona == "" { // a T3 sample names none: its session's
				persona = s.persona
			}
			if t.After(lastLine[persona]) {
				lastLine[persona] = t
			}
			s.obs = append(s.obs, obs{ts: t, login: login, rl: rl})
			if rl && login != "" {
				if sessionMax[id] == nil {
					sessionMax[id] = map[string]bool{}
				}
				sessionMax[id][login] = true
			}
			return nil
		}},
		{"select session, min(coalesce(ts_first, ts_last)), max(coalesce(ts_last, ts_first)) from request" +
			" where coalesce(ts_first, ts_last) is not null group by session", func(r *sql.Rows) error {
			var id, first, last string
			if err := r.Scan(&id, &first, &last); err != nil {
				return err
			}
			s := get(id)
			var err error
			if s.first, err = parseTS(first); err != nil {
				return err
			}
			s.last, err = parseTS(last)
			return err
		}},
		{"select session, from_ts, coalesce(to_ts, ''), coalesce(project, ''), coalesce(account, 'unknown')" +
			" from assignment order by from_ts", func(r *sql.Rows) error {
			var id, from, to string
			var a asg
			if err := r.Scan(&id, &from, &to, &a.project, &a.account); err != nil {
				return err
			}
			var err error
			if a.from, err = parseTS(from); err != nil {
				return err
			}
			if to != "" {
				if a.to, err = parseTS(to); err != nil {
					return err
				}
			}
			s := get(id)
			s.asg = append(s.asg, a)
			return nil
		}},
		{"select session, ts, org from org_seen order by ts", func(r *sql.Rows) error {
			var id, ts, org string
			if err := r.Scan(&id, &ts, &org); err != nil {
				return err
			}
			t, err := parseTS(ts)
			if err != nil {
				return err
			}
			s := get(id)
			s.orgs = append(s.orgs, orgLine{ts: t, org: org})
			return nil
		}},
	}
	for _, l := range loads {
		rows, err := db.Query(l.q)
		if err != nil {
			return nil, nil, nil, err
		}
		for rows.Next() {
			if err := l.scan(rows); err != nil {
				rows.Close()
				return nil, nil, nil, err
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, nil, err
		}
	}
	for id, s := range out {
		for i := range s.obs {
			s.obs[i].max = LineAccount(s.obs[i].login, s.obs[i].rl, sessionMax[id]) == "max"
		}
	}
	// An organization's account is the one the statusline measured in its sessions; measured on both, it is none.
	// A line within Grace of a switch to another organization is not paired: after a new login the statusline can
	// write before the transcript names the new organization.
	measured := map[string]map[bool]bool{}
	for _, s := range out {
		for _, o := range s.obs {
			if l := s.org(o.ts); l != nil && s.org(o.ts.Add(Grace)).org == l.org {
				if measured[l.org] == nil {
					measured[l.org] = map[bool]bool{}
				}
				measured[l.org][o.max] = true
			}
		}
	}
	for org, rl := range measured {
		if len(rl) > 1 {
			both = append(both, org)
		}
	}
	sort.Strings(both)
	// An organization's login is the one its sessions' lines just before and just after its org lines both name; more
	// than one login, and it names none. Newest by then alone is not enough: a resumed session can be on a new login.
	logins := map[string]map[string]bool{}
	for _, s := range out {
		for _, l := range s.orgs {
			if login := s.around(l.ts); login != "" {
				if logins[l.org] == nil {
					logins[l.org] = map[string]bool{}
				}
				logins[l.org][login] = true
			}
		}
	}
	for _, s := range out {
		for i := range s.orgs {
			if ls := logins[s.orgs[i].org]; len(ls) == 1 {
				for login := range ls {
					s.orgs[i].login = login
				}
			}
			if rl := measured[s.orgs[i].org]; len(rl) == 1 {
				s.orgs[i].account = "enterprise"
				if rl[true] {
					s.orgs[i].account = "max"
				}
			}
		}
	}
	return out, lastLine, both, nil
}

type sample struct {
	ts               time.Time
	login            string // "" on a line from before the field or from a folder with no login
	kind             string
	responded        sql.NullBool // null: a line from before the field
	seven, five      sql.NullFloat64
	reset, fiveReset sql.NullInt64
}

func parseTS(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }

// measured: the line came with a response, so its figures are new; a line from before the field counts unless it is a
// heartbeat (Crius 23:11).
func (s sample) measured() bool {
	return s.responded.Valid && s.responded.Bool || !s.responded.Valid && s.kind != "heartbeat"
}

// AcctUse is one login's window as its own lines show it (the fields mean what Report's fields of the same name mean).
type AcctUse struct {
	Login, Name             string // Name: its accounts.toml row, or "login <hash>" when unlisted
	SevenPct, FivePct       float64
	SevenAt, FiveAt         time.Time
	Reset, FiveReset, Ended time.Time
	FiveKnown               bool
	// SevenMeasuredPct and SevenMeasuredAt: the highest 7d share a measurement of the window showed, and the newest
	// measurement showing it. SevenPct may be higher, from a line that measured nothing (a repeat, maybe of another
	// login's window); zero when no measurement came.
	SevenMeasuredPct float64
	SevenMeasuredAt  time.Time
}

// reduce keeps the samples of the current epoch and reads its figures from them. Resets only move forward, and an
// idle session's statusline can repeat an older window (older reset, lower share), so the epoch is the latest reset
// sampled and the share is the highest sampled for it, never the newest line's. Only samples of that epoch count as
// samples: an idle session's old-epoch heartbeat measures nothing now.
func reduce(samples []sample, now time.Time) ([]sample, AcctUse) {
	var u AcctUse
	// The epoch is the latest reset a measurement shows. A line that is not one repeats its session's last reading, which
	// can be another login's: a session started before its folder was signed into another login keeps the old login's
	// window, under the new login's name (ThinkPad 11-16: max2's later reset in a max3 heartbeat hid max3's 34%). Only
	// with no measurement at all does any line set it.
	var reset, measuredReset int64
	for _, s := range samples {
		reset = max(reset, s.reset.Int64)
		if s.measured() {
			measuredReset = max(measuredReset, s.reset.Int64)
		}
	}
	if measuredReset > 0 {
		reset = measuredReset
	}
	var cur []sample
	for _, s := range samples {
		if math.Abs(float64(s.reset.Int64-reset)) < 3600 {
			cur = append(cur, s)
		}
	}
	if len(cur) == 0 {
		return cur, u
	}
	var fiveReset int64
	for _, s := range cur {
		if s.five.Valid {
			fiveReset = max(fiveReset, s.fiveReset.Int64)
		}
	}
	for _, s := range cur {
		u.SevenPct = math.Max(u.SevenPct, s.seven.Float64)
		if s.five.Valid && math.Abs(float64(s.fiveReset.Int64-fiveReset)) < 600 {
			u.FivePct = math.Max(u.FivePct, s.five.Float64)
		}
	}
	for _, s := range cur {
		// A measurement is a line that came with a response; a line from before the field, one that is not a
		// heartbeat (Crius 23:11).
		if !s.measured() {
			continue
		}
		if s.seven.Float64 >= u.SevenMeasuredPct { // samples come in time order: the newest of the highest
			u.SevenMeasuredPct, u.SevenMeasuredAt = s.seven.Float64, s.ts
		}
		if s.seven.Float64 == u.SevenPct {
			u.SevenAt = s.ts
		}
		if s.five.Valid && math.Abs(float64(s.fiveReset.Int64-fiveReset)) < 600 && s.five.Float64 == u.FivePct {
			u.FiveAt = s.ts
		}
	}
	u.Reset = time.Unix(reset, 0)
	if !u.Reset.After(now) {
		u.Ended, u.Reset, u.SevenPct = u.Reset, time.Time{}, 0
		u.SevenMeasuredPct, u.SevenMeasuredAt = 0, time.Time{}
	}
	u.FiveKnown = fiveReset > 0
	if r := time.Unix(fiveReset, 0); fiveReset > 0 && r.After(now) {
		u.FiveReset = r
	} else {
		u.FivePct = 0
	}
	return cur, u
}

// Build makes the report as of now.
func Build(db Querier, p Projects, now time.Time) (*Report, error) {
	rep := &Report{Now: now, spentBy: map[string]time.Time{}}
	ss, lastLine, both, err := sessions(db, p)
	if err != nil {
		return nil, err
	}
	ok, err := loadRules(db, p.EnterpriseOK)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(ss))
	for id := range ss {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		last := ss[id].last // a session known only from the statusline has no request: its newest line is the last
		if n := len(ss[id].obs); n > 0 && ss[id].obs[n-1].ts.After(last) {
			last = ss[id].obs[n-1].ts
		}
		for _, v := range ss[id].guard(id, ok) {
			if !last.IsZero() && now.Sub(last) > Gap {
				v.Ended = last
			}
			rep.Violations = append(rep.Violations, v)
		}
	}

	// A line without a seven-day share and reset measured nothing: it neither covers a request nor counts as a
	// sample (it would read as 0%).
	// Every machine's rows give each login its window (other machines' come from the sign-in sweep's copies: B2); the
	// figures that mix logins (pace, last sample, coverage of this Mac's requests) are this Mac's rows alone.
	rows, err := db.Query("select ts, sample_kind, responded, seven_day_pct, epoch, five_hour_pct, five_reset, coalesce(login, ''), host" +
		" from quota left join quota_response using (source_key)" +
		" where account = 'max' and seven_day_pct is not null and epoch is not null order by ts")
	if err != nil {
		return nil, err
	}
	var samples []sample
	byLogin, filed := map[string][]sample{}, map[string]time.Time{}
	for rows.Next() {
		var s sample
		var ts, host string
		if err := rows.Scan(&ts, &s.kind, &s.responded, &s.seven, &s.reset, &s.five, &s.fiveReset, &s.login, &host); err != nil {
			rows.Close()
			return nil, err
		}
		if s.ts, err = parseTS(ts); err != nil {
			rows.Close()
			return nil, err
		}
		// Each login has its own window: its figures come from its own lines alone, of any machine. The figures
		// below them mix every login (lines from before the field name none).
		if s.login != "" {
			byLogin[s.login] = append(byLogin[s.login], s)
		}
		if host == "mac" && s.kind != UsageKind { // a usage read is of one login, whether this Mac used it or not
			samples = append(samples, s)
		} else if s.ts.After(filed[host]) {
			filed[host] = s.ts
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rep.AvgPerDay = avgPerDay(samples, now)
	start := now.Add(-week)
	rep.byLogin, rep.filed = byLogin, filed
	newest := map[string]time.Time{} // per login: its newest sample of its own current window, if not ended yet
	for login, ls := range byLogin {
		cur, u := reduce(ls, now)
		if n := len(cur); n > 0 && u.Ended.IsZero() {
			newest[login] = cur[n-1].ts
		}
		u.Login, u.Name = login, p.Accounts.Name(login)
		rep.Accounts = append(rep.Accounts, u)
	}
	sort.Slice(rep.Accounts, func(i, j int) bool {
		a, b := rep.Accounts[i], rep.Accounts[j]
		if ua, ub := p.Accounts.Of(a.Login) == nil, p.Accounts.Of(b.Login) == nil; ua != ub {
			return ub // listed accounts first
		}
		return a.Name < b.Name
	})
	samples, u := reduce(samples, now)
	if n := len(samples); n > 0 {
		last := samples[n-1]
		rep.LastSample, rep.LastKind = last.ts, last.kind
		rep.SevenPct, rep.FivePct, rep.SevenAt, rep.FiveAt = u.SevenPct, u.FivePct, u.SevenAt, u.FiveAt
		rep.Reset, rep.FiveReset, rep.Ended, rep.FiveKnown = u.Reset, u.FiveReset, u.Ended, u.FiveKnown
		if !rep.Reset.IsZero() {
			start = rep.Reset.Add(-week)
			rep.Passed = math.Min(1, math.Max(0, float64(now.Sub(start))/float64(week)))
			rep.Day = int(now.Sub(start)/(24*time.Hour)) + 1
		}
	}

	// Requests since the epoch start (or the last 7 days when no epoch is known), and enterprise since local
	// midnight even when the Max epoch started later.
	y, m, d := now.Local().Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.Local)
	from := start
	if today.Before(from) {
		from = today
	}
	rows, err = db.Query("select session, coalesce(ts_last, ts_first), cost_list_usd from request"+
		" where coalesce(ts_last, ts_first) >= ?", from.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	shares, entWeek, entDay := map[string]float64{}, map[string]float64{}, map[string]float64{}
	t3, err := loadT3(db, ss)
	if err != nil {
		return nil, err
	}
	maxSess := map[string]map[string]time.Time{} // per login, per session: newest Max request
	newestOpen := map[string]time.Time{}         // per persona: newest request of a session not on a known Max login
	newestMax := map[string]time.Time{}          // per login ("" when its line names none): newest Max request
	maxBy := map[string]map[string]time.Time{}   // per login, per project: newest Max request
	unknown := map[string]bool{}
	for rows.Next() {
		var sid, ts string
		var cost sql.NullFloat64
		if err := rows.Scan(&sid, &ts, &cost); err != nil {
			rows.Close()
			return nil, err
		}
		usd := cost.Float64
		t, err := parseTS(ts)
		if err != nil {
			rows.Close()
			return nil, err
		}
		s := ss[sid]
		if s == nil {
			s = &sess{}
		}
		project, account := s.project(t), s.account(t)
		if project == "" {
			project = "unknown"
		}
		entToday := account == "enterprise" && !t.Before(today)
		if entToday {
			rep.EntDay += usd
			entDay[project] += usd
		}
		if !cost.Valid && (entToday || !t.Before(start)) {
			rep.Unpriced++ // a model with no list price: its $ is missing, not 0
		}
		if t.Before(start) {
			continue
		}
		switch account {
		case "max":
			rep.MaxUSD += usd
			shares[project] += usd
			if !near(samples, t) {
				rep.Uncovered += usd
			}
		case "enterprise":
			rep.EntWeekUSD += usd
			entWeek[project] += usd
		default:
			rep.UnknownUSD += usd
			unknown[sid] = true
		}
		if account != "enterprise" {
			if l := s.spender(t); l != "" {
				if t.After(rep.spentBy[l]) {
					rep.spentBy[l] = t
				}
			} else if t.After(rep.spentAny) { // on no known login: it may be on any Max one
				rep.spentAny = t
			}
		}
		// A request on a known Max login is covered by that login's newest sample from any source, persona or machine
		// (loginStale; 11-28: work's T3 threads on max1 read "last statusline line 20:19" and STALE every hour while a
		// personal tab measured max1 6 min before). Every other session not known to be on enterprise needs a line of its
		// own persona to tell its account (a persona whose statusline never ran leaves all its sessions unknown).
		// Known gap (review 11-28 P2): the login is the session's newest line at any age, so a session that moves account
		// while its persona's statusline is dead still counts to the old login; the store cannot tell a T3 thread from a
		// tab, which a per-session check would need.
		l := s.login(t)
		if account != "enterprise" && (account != "max" || l == "") && t.After(newestOpen[s.persona]) {
			newestOpen[s.persona] = t
		}
		if account == "max" {
			if t.After(newestMax[l]) {
				newestMax[l] = t
			}
			if maxBy[l] == nil {
				maxBy[l] = map[string]time.Time{}
			}
			if t.After(maxBy[l][project]) {
				maxBy[l][project] = t
			}
			if maxSess[l] == nil {
				maxSess[l] = map[string]time.Time{}
			}
			if t.After(maxSess[l][sid]) {
				maxSess[l][sid] = t
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rep.Shares, rep.EntWeek, rep.EntToday = sorted(shares), sorted(entWeek), sorted(entDay)
	rep.UnknownSessions = len(unknown)
	rep.SpentAt = rep.spentAny
	for _, t := range rep.spentBy {
		if t.After(rep.SpentAt) {
			rep.SpentAt = t
		}
	}
	// A session on no known Max login may be on any of them: every listed Max login measured within Gap of its request
	// (the usage read, from any source) leaves nothing of it unmeasured, whatever its persona's lines say (12-07 05:09).
	everyLogin := everyMaxLogin(p.Accounts, measuredNewest(byLogin, now))
	for persona, t := range newestOpen {
		if now.Sub(t) > Gap || !everyLogin.IsZero() && t.Sub(everyLogin) <= Gap {
			continue
		}
		switch last := lastLine[persona]; {
		case last.IsZero():
			rep.Stale = append(rep.Stale, persona+": no statusline line yet")
		case t.Sub(last) > Gap: // a request went unmeasured for longer than Gap; idle after a late one is not (live 11-07 20:27)
			rep.Stale = append(rep.Stale, persona+": last statusline line "+when(last))
			rep.staleAt(rep.Stale[len(rep.Stale)-1], last)
		}
	}
	sort.Strings(rep.Stale)
	// Lines can keep coming while none measures the current epoch (an idle session repeating an old window), so
	// open Max sessions also need a current-epoch sample: of their own login's window, as each login has its own
	// (live 10-23: max1's later reset hid max2's samples). A session whose line names no login takes any sample. A
	// login whose newest request came before its week began has no session open in that week: nothing to sample
	// (live 10-29 00:06: max1 reset at 00:00 after its sessions had moved to max2 and max3).
	rep.newestMax, rep.maxBy, rep.as, rep.personaStale = newestMax, maxBy, p.Accounts, len(rep.Stale) > 0
	rep.maxSess, rep.t3 = maxSess, t3
	rep.loginStale(newest)
	if rep.LastSample.IsZero() {
		rep.Reasons = append(rep.Reasons, "no quota sample yet")
	}
	for _, st := range rep.Stale {
		rep.Reasons = append(rep.Reasons, staleReason+st)
	}
	if !rep.Ended.IsZero() {
		rep.Reasons = append(rep.Reasons, "epoch ended "+when(rep.Ended)+", no sample since")
	}
	for _, org := range both {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("organization %s seen on both accounts: its sessions stay unknown",
			org[:min(8, len(org))]))
	}
	if rep.UnknownUSD > 0 {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("account unknown for %s in %d sessions (not measured)",
			money(rep.UnknownUSD), rep.UnknownSessions))
	}
	if rep.Unpriced > 0 {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("%d requests with no list price", rep.Unpriced))
	}
	rep.Status = "complete"
	if len(rep.Reasons) > 0 {
		rep.Status = "partial"
	}
	return rep, nil
}

// near says whether a sample lies within Gap of t; samples are sorted by time.
func near(samples []sample, t time.Time) bool {
	i := sort.Search(len(samples), func(i int) bool { return !samples[i].ts.Before(t) })
	if i < len(samples) && samples[i].ts.Sub(t) <= Gap {
		return true
	}
	return i > 0 && t.Sub(samples[i-1].ts) <= Gap
}

func sorted(m map[string]float64) []Share {
	var out []Share
	for p, v := range m {
		out = append(out, Share{p, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].USD != out[j].USD {
			return out[i].USD > out[j].USD
		}
		return out[i].Project < out[j].Project
	})
	return out
}

// Runout is when the seven-day quota runs out at the epoch's average pace; zero when it is not known.
// avgPerDay is the seven-day share used per day over the last 7 days of samples: per epoch, its highest share in
// the window less its highest share before the window (0 for an epoch that began inside it). It is 0 unless samples
// reach back 7 days, since a shorter history cannot give a 7-day average.
func avgPerDay(samples []sample, now time.Time) float64 {
	from := now.Add(-week)
	if len(samples) == 0 || samples[0].ts.After(from) {
		return 0
	}
	var keys []int64
	epoch := func(reset int64) int64 { // resets of one epoch differ by seconds
		for _, k := range keys {
			if math.Abs(float64(k-reset)) < 3600 {
				return k
			}
		}
		keys = append(keys, reset)
		return reset
	}
	before, in := map[int64]float64{}, map[int64]float64{}
	for _, s := range samples {
		e := epoch(s.reset.Int64)
		if s.ts.Before(from) {
			before[e] = math.Max(before[e], s.seven.Float64)
		} else if !s.ts.After(now) {
			in[e] = math.Max(in[e], s.seven.Float64)
		}
	}
	used := 0.0
	for e, v := range in {
		used += math.Max(0, v-before[e])
	}
	return used / 7
}

// PerDay is this epoch's seven-day share used per day so far.
func (r *Report) PerDay() float64 {
	if r.Passed <= 0 {
		return 0
	}
	return r.SevenPct / (r.Passed * 7)
}

// PaceHigh is the pace push rule (design §8): 60% or more by day 3, or from day 2 faster than the 7-day average.
func (r *Report) PaceHigh() bool {
	return !r.Reset.IsZero() && (r.SevenPct >= 60 && r.Day <= 3 ||
		r.Day >= 2 && r.AvgPerDay > 0 && r.PerDay() > r.AvgPerDay)
}

// RunsOut: from day 2, the share passes 100% before resets_at at this pace (design §8).
func (r *Report) RunsOut() bool {
	ro := r.Runout()
	return r.Day >= 2 && r.SevenPct < 100 && !ro.IsZero() && ro.Before(r.Reset)
}

func (r *Report) Runout() time.Time {
	if r.Reset.IsZero() || r.SevenPct <= 0 {
		return time.Time{}
	}
	start := r.Reset.Add(-week)
	return start.Add(time.Duration(float64(r.Now.Sub(start)) * 100 / r.SevenPct))
}

func money(v float64) string {
	if v < 10 {
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("$%.0f", v)
}

func list(ss []Share, total float64, n int) string {
	if len(ss) == 0 {
		return "none"
	}
	var parts []string
	for i, s := range ss {
		if i == n {
			parts = append(parts, fmt.Sprintf("+%d more", len(ss)-n))
			break
		}
		if total > 0 {
			parts = append(parts, fmt.Sprintf("%s %s (%.0f%%)", s.Project, money(s.USD), 100*s.USD/total))
		} else {
			parts = append(parts, s.Project+" "+money(s.USD))
		}
	}
	return strings.Join(parts, ", ")
}

func when(t time.Time) string { return t.Local().Format("Mon 01-02 15:04") }

// AccountsText is each login's seven-day share and reset: "max1 7d 40% (resets Fri 10-23 19:57) · max2 …".
func (r *Report) AccountsText() string {
	var parts []string
	for _, a := range r.Accounts {
		switch {
		case !a.Reset.IsZero():
			parts = append(parts, fmt.Sprintf("%s 7d %.0f%% (resets %s)", a.Name, a.SevenPct, when(a.Reset)))
		case !a.Ended.IsZero():
			parts = append(parts, fmt.Sprintf("%s epoch ended %s", a.Name, when(a.Ended)))
		}
	}
	return strings.Join(parts, " · ")
}

// Text is the `quota` command's answer (design §4: two blocks, ~200 tokens).
func (r *Report) Text() string {
	var b strings.Builder
	b.WriteString(r.Status + "\n")
	for _, why := range r.Reasons {
		b.WriteString("  " + why + "\n")
	}
	fmt.Fprintf(&b, "quota · built %s", r.Now.Local().Format("2006-01-02 15:04"))
	if r.LastSample.IsZero() {
		b.WriteString("\n")
	} else {
		fmt.Fprintf(&b, " · last sample %s (%s, %.0f min ago)\n", when(r.LastSample), r.LastKind,
			r.Now.Sub(r.LastSample).Minutes())
	}
	b.WriteString("Subscription (Max, both personas):")
	if r.Reset.IsZero() {
		if !r.Ended.IsZero() {
			fmt.Fprintf(&b, " epoch ended %s, no sample in the new one yet\n", when(r.Ended))
		} else {
			b.WriteString(" epoch unknown\n")
		}
	} else {
		fmt.Fprintf(&b, " epoch ends %s · day %d of 7 · time passed %.0f%%\n", when(r.Reset), r.Day, 100*r.Passed)
		fmt.Fprintf(&b, "  observed 7d %.0f%%", r.SevenPct)
		if r.Passed > 0 {
			fmt.Fprintf(&b, " · pace %.2fx time passed", r.SevenPct/100/r.Passed)
		}
		if r.AvgPerDay > 0 {
			fmt.Fprintf(&b, " · %.1f%%/day (7-day average %.1f%%/day)", r.PerDay(), r.AvgPerDay)
		}
		if ro := r.Runout(); !ro.IsZero() && ro.Before(r.Reset) {
			fmt.Fprintf(&b, " · runs out ~%s at this pace", when(ro))
		}
		if !r.FiveReset.IsZero() {
			fmt.Fprintf(&b, " · 5h %.0f%% (resets %s)", r.FivePct, r.FiveReset.Local().Format("15:04"))
		}
		b.WriteString("\n")
	}
	if len(r.Accounts) > 0 {
		b.WriteString("  by account: " + r.AccountsText() + "\n")
	}
	pct := 0.0
	if r.MaxUSD > 0 {
		pct = 100 * r.Uncovered / r.MaxUSD
	}
	fmt.Fprintf(&b, "  list price on Max %s · uncovered %s (%.0f%%, no sample within 45 min) · account unknown %s\n",
		money(r.MaxUSD), money(r.Uncovered), pct, money(r.UnknownUSD))
	fmt.Fprintf(&b, "  by project: %s\n", list(r.Shares, r.MaxUSD, 6))
	if r.Unpriced > 0 {
		fmt.Fprintf(&b, "  unpriced: %d requests have a model with no list price; their $ is missing above\n", r.Unpriced)
	}
	b.WriteString("Enterprise (Appxite API billing, list price): ")
	switch {
	case r.UnknownUSD == 0:
		fmt.Fprintf(&b, "week %s (%s) · today %s (%s)\n",
			money(r.EntWeekUSD), list(r.EntWeek, 0, 4), money(r.EntDay), list(r.EntToday, 0, 4))
	case r.EntWeekUSD+r.EntDay > 0: // that spend may be enterprise: the known totals are a floor
		fmt.Fprintf(&b, "unknown %s (account not measured) · at least week %s (%s) · today %s (%s)\n",
			money(r.UnknownUSD), money(r.EntWeekUSD), list(r.EntWeek, 0, 4), money(r.EntDay), list(r.EntToday, 0, 4))
	default: // nothing known to be enterprise: no "$0.00 (none)" next to unmeasured spend
		fmt.Fprintf(&b, "unknown %s (account not measured)\n", money(r.UnknownUSD))
	}
	if r.EntUsage != nil {
		b.WriteString("  " + r.EntUsage.Text() + "\n")
	}
	if r.UnknownSessions > 0 {
		fmt.Fprintf(&b, "  guard: not measured for %d session%s (account unknown)\n", r.UnknownSessions,
			map[bool]string{true: "", false: "s"}[r.UnknownSessions == 1])
	} else if len(r.Violations) == 0 {
		b.WriteString("  violations: none\n")
	}
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "  %s\n", v.Text())
	}
	return b.String()
}

// An alert must fit a bus line (300 runes, store.MaxLen; a longer one is cut at the end), so every variable part of
// it is bounded: a name to 10 runes in a push (40 in a guard or stale alert), a list to two names, $ to 7 runes.
// Full names, lists and $ are in `crius-rec quota`.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func short(name string) string { return clip(name, 10) }

// cash is $ in at most 7 runes: $9999 or less as money() says it, then $10.0k, $1.0M, $1.0B, $1.0T.
func cash(v float64) string {
	if v < 9999.5 {
		return money(v)
	}
	for _, unit := range []string{"k", "M", "B", "T"} {
		if v /= 1000; v < 999.95 {
			return fmt.Sprintf("$%.1f%s", v, unit)
		}
	}
	return ">$999T"
}

// Burners is the top n Max projects with their share of Max $ (when there is a Max $ to share).
func (r *Report) Burners(n int) string {
	var out []string
	for _, s := range r.Shares[:min(n, len(r.Shares))] {
		if r.MaxUSD > 0 {
			out = append(out, fmt.Sprintf("%s %.0f%%", short(s.Project), 100*s.USD/r.MaxUSD))
		} else { // all Max requests unpriced: no share to say
			out = append(out, short(s.Project))
		}
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

// pace is the speed part of the pace and runout pushes.
func (r *Report) pace() string {
	t := fmt.Sprintf("7d %.0f%% on day %d (%.1f%%/day", r.SevenPct, r.Day, r.PerDay())
	if r.AvgPerDay > 0 && r.PerDay() > r.AvgPerDay {
		t += fmt.Sprintf(", faster than the 7-day average %.1f%%/day", r.AvgPerDay)
	}
	return t + ")"
}

func (r *Report) suggestion() string {
	if len(r.Shares) == 0 {
		return ""
	}
	return " · suggestion: slow " + short(r.Shares[0].Project) + " until the reset"
}

// PaceText is the pace push (design §8): speed, top burners, one suggestion.
func (r *Report) PaceText() string {
	return "quota pace high: " + r.pace() + " · top burners: " + r.Burners(2) + r.suggestion() + ". " + r.entWeek()
}

// MaxOnly is the owner's rule a quota push ends on (11-07, 11-08): the enterprise account is never a fallback, and when
// every Max account is spent all work stops until a reset.
const MaxOnly = "never the enterprise account; all Max spent means all work stops until a reset"

// RunoutText is the push when the subscription will be used up before the reset at this pace (design §8). It also
// carries the pace facts and suggestion, so it can stand for the pace push when both are due in one run; it is the
// longest push, so its wording is the shortest.
func (r *Report) RunoutText() string {
	t := fmt.Sprintf("quota runs out ~%s: 7d %.0f%% day %d, %.1f%%/day", when(r.Runout()), r.SevenPct, r.Day, r.PerDay())
	if r.AvgPerDay > 0 && r.PerDay() > r.AvgPerDay {
		t += fmt.Sprintf(" (7-day avg %.1f)", r.AvgPerDay)
	}
	if len(r.Shares) > 0 {
		t += " · top burner " + r.Burners(1) + ", slow it"
	}
	return t + " · at the limit use the next Max account, " + MaxOnly + " · " + r.entWeek()
}

// UsedUpText is the push when the subscription is used up (design §8, D1).
func (r *Report) UsedUpText() string {
	return fmt.Sprintf("quota used up: 7d %.0f%% until %s. Move its sessions to the next Max account (soonest reset"+
		" under 95%%), %s. %s", r.SevenPct, when(r.Reset), MaxOnly, r.entWeek())
}

// entWeek is the enterprise $ of the week for a push (the total: by project is in `crius-rec quota`, and a push must
// fit a bus line). Spend whose account is unknown may be enterprise, so it is said as unknown and the known $ as a
// floor, never "$0.00 (none)".
func (r *Report) entWeek() string {
	switch {
	case r.UnknownUSD == 0:
		return fmt.Sprintf("Enterprise this week %s.", cash(r.EntWeekUSD))
	case r.EntWeekUSD > 0:
		return fmt.Sprintf("Enterprise this week ≥ %s + unknown %s.", cash(r.EntWeekUSD), cash(r.UnknownUSD))
	}
	return fmt.Sprintf("Enterprise this week unknown %s (not measured).", cash(r.UnknownUSD))
}

// Text is the violation as the `quota` report says it, names in full.
func (v Violation) Text() string { return v.text(1 << 30) }

// AlertText is the violation as an alert: names clipped so the instruction fits a bus line.
func (v Violation) AlertText() string { return v.text(40) }

func (v Violation) text(n int) string {
	id := v.Session
	if len(id) > 8 {
		id = id[:8]
	}
	ended := !v.Ended.IsZero()
	switch {
	case v.Kind == "s1" && ended:
		return fmt.Sprintf("S1 personal work on the enterprise account: session %s, project %s (account from %s),"+
			" ended %s; Appxite paid for it. Run this project on the Max account.", id, clip(v.Project, n),
			clip(v.Source, n), when(v.Ended))
	case v.Kind == "unmapped" && ended:
		return fmt.Sprintf("enterprise session %s (ended %s) has no known project (account from %s):"+
			" never the enterprise account (owner 11-07): run its work on a Max account.", id, when(v.Ended), clip(v.Source, n))
	case v.Kind == "s1":
		return fmt.Sprintf("S1 personal work on the enterprise account: session %s, project %s (account from %s);"+
			" Appxite pays for it. Stop it or move it to the Max account.", id, clip(v.Project, n), clip(v.Source, n))
	case v.Kind == "unmapped":
		return fmt.Sprintf("enterprise session %s has no known project (account from %s): never the enterprise"+
			" account (owner 11-07): stop it or move it to a Max account.", id, clip(v.Source, n))
	}
	return fmt.Sprintf("account mismatch in session %s (project %s): %s.", id, clip(v.Project, n), clip(v.Source, 2*n))
}

// StaleText is the alert for one stale entry of Report.Stale (design §5).
func StaleText(entry string) string {
	if strings.Contains(entry, t3Entry) {
		return "quota/max STALE: the T3 quota reader is not measuring (" + clip(entry, 160) +
			"); see \"T3 quota\" in ~/.crius/logs/ingest.log and T3's provider logs"
	}
	return "quota/max STALE: requests ran over 45 min after the statusline sampler's last line (" +
		clip(entry, 80) + "); is crius-statusline in that persona's statusLine and working?"
}

func (r *Report) staleAt(entry string, t time.Time) {
	if r.StaleAt == nil {
		r.StaleAt = map[string]time.Time{}
	}
	r.StaleAt[entry] = t
}

// everyMaxLogin is the oldest of the listed Max logins' newest samples of their current window: zero when there is no
// Max row, one is signed into no login (nothing reads its share) or one has no such sample.
func everyMaxLogin(as *Accounts, newest map[string]time.Time) time.Time {
	var oldest time.Time
	if as == nil {
		return oldest
	}
	for _, a := range as.Rows {
		if a.Plan != "max" {
			continue
		}
		t, ok := newest[a.Login]
		if a.Login == "" || !ok {
			return time.Time{}
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	return oldest
}

// measuredNewest is each login's newest measurement of its current window (a sample that came with a response, or a
// usage read): a heartbeat only repeats an old reading, so it measures no request (round 2 review).
func measuredNewest(byLogin map[string][]sample, now time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for login, ss := range byLogin {
		ss = append([]sample(nil), ss...)
		sort.SliceStable(ss, func(i, j int) bool { return ss[i].ts.Before(ss[j].ts) })
		cur, u := reduce(ss, now)
		if !u.Ended.IsZero() {
			continue
		}
		for _, s := range cur {
			if s.measured() && s.ts.After(out[login]) {
				out[login] = s.ts
			}
		}
	}
	return out
}

// staleReason opens the Reasons line of each Stale entry.
const staleReason = "stale sampler, open sessions of "

// Ago is how long d is, as the quota lines say it: "46 min", "6 h".
func Ago(d time.Duration) string { return ago(d) }

// loginStale adds the Stale entries of the open Max logins whose requests went unmeasured for over Gap: newest is each
// login's newest sample of its own current window. Build reads the store's samples; WithLines reads them again with the
// other machines' lines (11-26 05:38 and 09:22: max1 ran on the Legion, the ThinkPad and in T3 threads while the Mac's
// store had no max1 line for 45 min, and STALE woke Crius although those machines measured it every few minutes).
// A persona entry means no line at all came: the logins are not judged then.
func (rep *Report) loginStale(newest map[string]time.Time) {
	if rep.personaStale {
		return
	}
	began := map[string]time.Time{} // each login's week began then, as rep.Accounts (store or with hosts) reads it
	for _, a := range rep.Accounts {
		if !a.Ended.IsZero() {
			began[a.Login] = a.Ended
		} else if !a.Reset.IsZero() {
			began[a.Login] = a.Reset.Add(-week)
		}
	}
	now := rep.Now
	var logins []string
	for l, t := range rep.newestMax {
		if now.Sub(t) <= Gap && !t.Before(began[l]) {
			logins = append(logins, l)
		}
	}
	sort.Strings(logins)
	judged := map[string]bool{} // the logins given an entry by the statusline rule
	defer func() { rep.t3Stale(newest, began, judged) }()
	for _, l := range logins {
		name, last := "max account", newest[l]
		if l != "" {
			name += " " + rep.as.Name(l)
		} else {
			last = time.Time{}
			if rep.Ended.IsZero() {
				last = rep.LastSample
			}
			// A measured line of any login, or every Max login read (everyMaxLogin): a usage read of one login says nothing
			// of a request that may be on another.
			for l2, ss := range rep.byLogin {
				for _, s := range ss {
					if s.kind != UsageKind && s.measured() && !s.ts.Before(began[l2]) && s.ts.After(last) {
						last = s.ts
					}
				}
			}
			if t := everyMaxLogin(rep.as, measuredNewest(rep.byLogin, now)); t.After(last) {
				last = t
			}
		}
		if rep.newestMax[l].Sub(last) <= Gap { // no request of the login went unmeasured for longer than Gap
			continue
		}
		if rep.onlyT3(l, last) { // T3 logs an event only now and then (12-05 22:28): t3Stale judges them
			continue
		}
		judged[l] = true
		at := "none"
		if !last.IsZero() {
			at = when(last)
		}
		rep.Stale = append(rep.Stale, name+": newest current-epoch sample "+at)
		if !last.IsZero() {
			rep.staleAt(rep.Stale[len(rep.Stale)-1], last)
		}
		var projects []string
		for project, t := range rep.maxBy[l] {
			if now.Sub(t) <= Gap && !t.Before(began[l]) {
				projects = append(projects, project)
			}
		}
		sort.Strings(projects)
		if rep.StaleProjects == nil {
			rep.StaleProjects = map[string][]string{}
		}
		rep.StaleProjects[rep.Stale[len(rep.Stale)-1]] = projects
	}
}
