package wakewatch

// The sign-in watch. Every Max account's sign-in has a hard end (`claude auth status` → loginExpiresAt); when it passes,
// every session on that account stops, at night too, and nothing says so. Each run reads `claude auth status` of each Max
// config dir on the Mac and on the Legion (no model call) and wakes Crius once per account, state and day when the end
// is under 4 days away, has passed or the account is signed out, naming the exact command that renews it. A status that
// could not be read, or that names no end, is its own loud state, never OK; a read that failed wakes Crius only on the
// second failed run in a row (a CLI update swaps the binary for a moment). The enterprise dir (~/.claude-work) is never
// read. No secret file or keychain value is read here: only the CLI's own status output.
//
// The same run reads each login's weekly limit (11-16: max1 hit its week; Staffy's ThinkPad tabs sat idle for hours and
// nothing said so). The source is free: the statusline's quota spool of each machine (~/.crius/spool/quota.jsonl on the
// Mac, the Legion and the ThinkPad), whose lines carry each login's seven-day share and reset. No model is run. A login at
// or over 95% of its week, or at 100% (blocked until the reset), wakes Crius once per login, state and day with the reset
// time. A share under 95% last measured over weekStale ago, a window with no sample since its reset, a login no line
// names, a login or spool that could not be read: each is UNKNOWN, said loudly, never OK. A login is the 12-hex hash
// quota.LoginOf gives (of the account id in the dir's .claude.json; never a token or an email). The run keeps a copy of
// each other machine's spool, or why it could not be read, in ~/.crius/spool/hosts/ (quota.SaveHostSpool): Pick reads
// those (quota.HostLines) by the same rule, so the sweep and Pick give one answer per login (11-21).
//
// Known gaps (review 11-17, follow-ups): (1) a spool line names the login its folder held at render time, not the one its
// session runs on; quota.reduce now takes the window from measured lines only, which covers an idle session left on an
// old login, but a session still answering on the old login would bring the wrong window back (proper fix: tie each
// session to the login it first measured under). (2) Right after a weekly reset, until a measured line of the new week
// comes, the login reads as "reset, no sample since" (UNKNOWN), not the new week's share.

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/quota"
)

const (
	SigninOK      = "OK"
	SigninWarn    = "WARN"    // the end is under signinAhead away
	SigninExpired = "EXPIRED" // signed out, or the end has passed
	SigninUnknown = "UNKNOWN" // signed in, but the status names no end
	SigninUnread  = "UNREAD"  // the status could not be read or was not what it should be

	signinAhead = 4 * 24 * time.Hour

	WeekOK      = "OK"
	WeekNear    = "NEAR"    // at or over quota.Limit (95%) of the week
	WeekLimit   = "LIMIT"   // the week is used up: every session on the login waits for the reset
	WeekUnknown = "UNKNOWN" // no fresh sample, or a read failed: never OK

	// weekStale: a share under 95% measured longer ago than this may have risen since (other machines, other tabs).
	weekStale = 6 * time.Hour

	// MacClaude is the real CLI on the Mac: plain `claude` is the aitch wrapper.
	MacClaude = "~/.local/bin/claude"
	// LegionSSH runs a command on the Legion (its own key and known-hosts file).
	LegionSSH  = "~/.crius/state/quotes/build/legion/E"
	LegionHost = "crius@100.109.19.101"
	// ThinkPadSSH runs a command on the ThinkPad (Staffy's tmux team); the wrapper names the host itself.
	ThinkPadSSH = "~/.crius/state/staffy/thinkpad/T"
	// RemoteClaude finds the CLI on the Legion and the ThinkPad and puts it in $c: it lives under nvm, which a
	// non-interactive ssh shell has not on its PATH (11-15: a bare `claude` there was "command not found", so the status
	// printed no end date). With none found it says where it looked and exits ClaudeMissing (11-17: during a CLI update
	// the lookup came back empty, bash ran an empty command and the alert read "bash: line 1: : command not found").
	RemoteClaude = `c=$(ls -dv ~/.nvm/versions/node/*/bin/claude ~/.local/bin/claude 2>/dev/null | while read -r f; do [ -f "$f" ] && [ -x "$f" ] && echo "$f"; done | tail -1); ` +
		`[ -n "$c" ] || { echo "claude not found at ~/.nvm/versions/node/*/bin/claude ~/.local/bin/claude" >&2; exit 69; }; `
	// ClaudeMissing is the exit code of RemoteClaude when no CLI is there; [ -f ] leaves out a link whose target is gone
	// (an update swapping the binary), so that reads as not found too.
	ClaudeMissing = 69
	// SpoolRemote prints a remote machine's quota spool: nothing when it keeps none (the Legion runs no statusline).
	SpoolRemote = `f=~/.crius/spool/quota.jsonl; [ -e "$f" ] || exit 0; tail -n 20000 "$f"`
)

// remote is how the Mac reaches a machine: its ssh wrapper, and the host to name after it ("" when the wrapper names it).
type remote struct{ SSH, Target string }

// Remotes are the machines the watch reads besides the Mac.
var Remotes = map[string]remote{
	"legion":   {LegionSSH, LegionHost},
	"thinkpad": {ThinkPadSSH, ""},
}

// Hosts are every machine whose spool is read, the Mac ("") first; the others are quota.RemoteHosts, whose copies Pick reads.
var Hosts = append([]string{""}, quota.RemoteHosts...)

// LoginRemote prints the login (quota.LoginOf: the first 12 hex of the sha256 of the account id in the dir's
// .claude.json, ~/.claude.json for ~/.claude) of config dir on a remote machine, "" when none: never the id, a token or an email.
func LoginRemote(dir string) string {
	return `python3 -c "import json,hashlib,os,sys
d=os.path.expanduser(sys.argv[1]); f=os.path.join(d,'.claude.json')
if not os.path.exists(f) and os.path.realpath(d)==os.path.realpath(os.path.expanduser('~/.claude')): f=os.path.expanduser('~/.claude.json')
u=((json.load(open(f)).get('oauthAccount') or {}).get('accountUuid') or '') if os.path.exists(f) else ''
print(hashlib.sha256(u.encode()).hexdigest()[:12] if u else '')" ` + dir
}

// Account is one Max config dir: Host "" is the Mac, else a machine of Remotes ("legion", "thinkpad"); Dir is written as that machine's shell reads it.
type Account struct{ Name, Host, Dir string }

// Accounts are the Max config dirs. max2 is gone for good (owner 11-23). Never ~/.claude-work: the enterprise account is never run (owner 11-07).
var Accounts = []Account{
	{"personal", "", "~/.claude"},
	{"work-max", "", "~/.claude-work-max"},
	{"work-max3", "", "~/.claude-work-max3"},
	{"legion-max1", "legion", "~/.claude-work-max1"},
	{"legion-max3", "legion", "~/.claude-work-max3"},
	{"thinkpad-claude", "thinkpad", "~/.claude"},
	{"thinkpad-claude-max3", "thinkpad", "~/.claude-max3"},
}

// Shell gives the command line that runs `claude auth <sub>` for the account on its machine, as a shell on that machine
// (the Mac) or the ssh wrapper (the Legion, the ThinkPad) reads it. tty asks ssh for a terminal, which `auth login` needs.
func (a Account) Shell(sub string, tty bool) string {
	if a.Host == "" {
		return "CLAUDE_CONFIG_DIR=" + a.Dir + " " + MacClaude + " auth " + sub
	}
	t := ""
	if tty {
		t = "-t "
	}
	r := Remotes[a.Host]
	if r.Target != "" {
		t += r.Target + " "
	}
	return r.SSH + " " + t + "'" + a.Remote(sub) + "'"
}

// Remote is the command a remote machine's shell runs for `claude auth <sub>`.
func (a Account) Remote(sub string) string {
	return RemoteClaude + "CLAUDE_CONFIG_DIR=" + a.Dir + ` "$c" auth ` + sub
}

// Renew is the exact command that signs the account in again.
func (a Account) Renew() string { return a.Shell("login", true) }

func (a Account) where() string {
	if a.Host == "" {
		return "Mac " + a.Dir
	}
	return a.Host + " " + a.Dir
}

// SigninRow is one account's state; End is zero when not known. Login is the dir's login ("" when not known) and
// LoginName its accounts.toml name; Week is its login's weekly state (WeekPct of the week used, WeekReset when it resets,
// zero when not known).
type SigninRow struct {
	Account
	State string
	End   time.Time
	Why   string

	Login, LoginName string
	Week             string
	WeekPct          float64
	WeekReset        time.Time
	WeekWhy          string
	loginFailed      bool // the dir's login could not be read
	// ended: its week reset then with no sample since (zero otherwise); sinceReset says what the store shows after it.
	ended time.Time
	// OffList: the dir's login is in no row of accounts.toml (a Mac dir also counts when a row names the dir itself), so it
	// is not an account Crius runs on (11-26: max3's row came out, unpaid, and its week UNKNOWN woke Crius each night).
	// Its sign-in and week raise no alert; the table says so. Only set when accounts.toml was read, has rows and each
	// row has a login: with none, or a row whose folders read no login (signed out on the Mac), no login is known to
	// be off the list, and every row alerts.
	OffList bool
}

// SigninReads are what the watch reads on each machine; none runs a model.
type SigninReads struct {
	Status func(Account) ([]byte, error)     // `claude auth status` (JSON) of the account
	Login  func(Account) (string, error)     // the login of its config dir (quota.LoginOf, LoginRemote)
	Spool  func(host string) ([]byte, error) // the machine's quota spool lines; nil when it keeps none
}

// SigninWatch is one read of every account: a row each, in the order of Accounts, each machine whose spool could not
// be read (host -> why), each machine's spool lines that were not JSON and were skipped (host -> how many), and each
// machine whose copy for Pick could not be written (host -> why; Pick then says its copy is old).
type SigninWatch struct {
	Rows    []SigninRow
	Unread  map[string]string
	Bad     map[string]int
	CopyErr map[string]string
}

var loginHash = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Signins reads every account and spool at once (one slow or dead machine must not hold up the rest). home is Crius's
// folder: its accounts.toml names each login.
func Signins(r SigninReads, home string, now time.Time) SigninWatch {
	w := SigninWatch{Rows: make([]SigninRow, len(Accounts)), Unread: map[string]string{}, Bad: map[string]int{}, CopyErr: map[string]string{}}
	lgs := make([]string, len(Accounts))
	lgErr := make([]error, len(Accounts))
	spools := make([][]byte, len(Hosts))
	spErr := make([]error, len(Hosts))
	var wg sync.WaitGroup
	for i, a := range Accounts {
		wg.Add(2)
		go func() {
			defer wg.Done()
			b, err := r.Status(a)
			w.Rows[i] = signin(a, b, err, now)
		}()
		go func() {
			defer wg.Done()
			lgs[i], lgErr[i] = r.Login(a)
		}()
	}
	for i, h := range Hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spools[i], spErr[i] = r.Spool(h)
		}()
	}
	wg.Wait()

	var lines []quota.Line
	for i, h := range Hosts {
		if h != "" { // the copy Pick reads (quota.HostLines): the same lines, no ssh of its own
			if err := quota.SaveHostSpool(home, h, spools[i], spErr[i], now); err != nil {
				w.CopyErr[h] = err.Error()
			}
		}
		if spErr[i] != nil {
			w.Unread[hostName(h)] = spErr[i].Error()
			continue
		}
		ls, bad := quota.ParseSpool(spools[i])
		if bad > 0 {
			w.Bad[hostName(h)] = bad
		}
		lines = append(lines, ls...)
	}
	// T3 threads have no statusline: their samples are only in the store (quota.T3Lines; 12-06 00:06 max1 read "last
	// measured 27h ago" while a T3 sample 3 min old had it at 78%). A store that cannot be read is a source unread.
	if t3, err := quota.T3Lines(home, now); err != nil {
		w.Unread[t3Source] = err.Error()
	} else {
		lines = append(lines, t3...)
	}
	weeks := quota.Weeks(lines, now)
	as, asErr := quota.LoadAccounts(home)
	for i := range w.Rows {
		w.Rows[i].week(lgs[i], lgErr[i], weeks, as, asErr, w.Unread, now)
	}
	sinceReset(w, home)
	return w
}

// macDir is a Mac dir of Accounts ("~/..."), ~ expanded.
func macDir(dir string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(dir, "~/") {
		return filepath.Join(h, dir[2:])
	}
	return dir
}

func hostName(h string) string {
	if h == "" {
		return "mac"
	}
	return h
}

// week sets the row's weekly state from its login's window.
func (r *SigninRow) week(login string, err error, weeks map[string]quota.Week, as *quota.Accounts, asErr error, unread map[string]string, now time.Time) {
	r.Week = WeekUnknown
	switch {
	case err != nil:
		r.WeekWhy, r.loginFailed = "could not read the dir's login: "+err.Error(), true
		return
	case login == "":
		r.WeekWhy = "the dir names no login (.claude.json has no account)"
		return
	case !loginHash.MatchString(login):
		r.WeekWhy = fmt.Sprintf("the login read is not a login (%d bytes)", len(login))
		return
	}
	r.Login, r.LoginName = login, "login "+login
	if asErr == nil {
		r.LoginName = as.Name(login)
		r.OffList = len(as.Rows) > 0 && !slices.ContainsFunc(as.Rows, func(a quota.Acct) bool { return a.Login == "" }) &&
			as.Of(login) == nil && (r.Host != "" || as.Dir(macDir(r.Dir)) == nil)
	}
	var blind string
	if len(unread) > 0 {
		blind = "; spool unread on " + strings.Join(slices.Sorted(maps.Keys(unread)), ", ")
	}
	wk, ok := weeks[login]
	switch {
	case !ok:
		r.WeekWhy = "no statusline sample of this login in any spool read" + blind
	case wk.Reset.IsZero():
		r.WeekWhy = "its week reset " + wk.Ended.Format(time.RFC3339) + "; no sample since" + blind
		r.ended = wk.Ended
	case wk.SevenPct >= 100:
		r.Week, r.WeekPct, r.WeekReset = WeekLimit, wk.SevenPct, wk.Reset
		r.WeekWhy = "week used up; blocked until the reset"
	case wk.SevenPct >= quota.Limit:
		r.Week, r.WeekPct, r.WeekReset = WeekNear, wk.SevenPct, wk.Reset
		r.WeekWhy = fmt.Sprintf("at or over %d%% of the week", quota.Limit)
	case wk.Measured.IsZero() || now.Sub(wk.Measured) > weekStale:
		r.WeekPct, r.WeekReset = wk.SevenPct, wk.Reset
		r.WeekWhy = fmt.Sprintf("last measured %s at %v%%: it may have risen since", ago(now, wk.Measured, wk.Seen), wk.SevenPct) + blind
	default:
		r.Week, r.WeekPct, r.WeekReset = WeekOK, wk.SevenPct, wk.Reset
		r.WeekWhy = "measured " + ago(now, wk.Measured, wk.Seen) + blind
	}
}

// ago is how long ago a measurement was, in whole hours past one hour; with none, the newest line of any kind.
func ago(now, measured, seen time.Time) string {
	if measured.IsZero() {
		return "never this window (newest line " + now.Sub(seen).Truncate(time.Minute).String() + " ago)"
	}
	d := now.Sub(measured)
	if d >= time.Hour {
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dm ago", int(d/time.Minute))
}

func signin(a Account, b []byte, err error, now time.Time) SigninRow {
	r := SigninRow{Account: a, State: SigninUnread}
	if err != nil {
		r.Why = "could not read claude auth status: " + err.Error()
		return r
	}
	var s struct {
		LoggedIn       *bool   `json:"loggedIn"`
		LoginExpiresAt *string `json:"loginExpiresAt"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		// the output itself is not quoted: plain text from a future CLI could carry the account's email
		r.Why = fmt.Sprintf("could not read claude auth status: not JSON (%d bytes: %v)", len(b), err)
		return r
	}
	if s.LoggedIn == nil {
		r.Why = "could not read claude auth status: no loggedIn field"
		return r
	}
	if !*s.LoggedIn {
		r.State, r.Why = SigninExpired, "signed out (loggedIn false)"
		return r
	}
	if s.LoginExpiresAt == nil || *s.LoginExpiresAt == "" {
		r.State, r.Why = SigninUnknown, "signed in, but claude auth status gives no loginExpiresAt: the end is unknown"
		return r
	}
	end, err := time.Parse(time.RFC3339, *s.LoginExpiresAt)
	if err != nil {
		r.Why = fmt.Sprintf("could not read claude auth status: loginExpiresAt %q is no time", *s.LoginExpiresAt)
		return r
	}
	r.End = end
	switch left := end.Sub(now); {
	case left <= 0:
		r.State, r.Why = SigninExpired, "the sign-in ended"
	case left < signinAhead:
		r.State, r.Why = SigninWarn, span(left)+" left"
	default:
		r.State, r.Why = SigninOK, span(left)+" left"
	}
	return r
}

func span(d time.Duration) string {
	h := int(d / time.Hour)
	return fmt.Sprintf("%dd %dh", h/24, h%24)
}

// signins gives one alert per account whose sign-in is not OK, one per login whose week is not OK (its rows share it),
// one per row whose login is not known, and one per machine whose spool could not be read: each raised only when due,
// once per key (account or login, and state) and day (the day as d.Now's clock reads it), so the 5 min runs and the 20
// min resend say it once. A new state the same day says it again. An alert that comes from a failed read (UNREAD, a spool
// that could not be read) is raised only once the read failed lookMisses runs in a row (st.SigninMiss, counted by misses
// as every failed look is: looks.go; 11-17: five false wakes in 70 minutes, each read fine by hand a minute later); one
// good read starts the count again. A week UNKNOWN waits while any read failed this run for the first time (it may be only that).
// Each account whose sign-in needs renewing (WARN, EXPIRED) also gets an owner-queue card (signinCards), and so does each
// Falcon poll source whose polls all fail (falcon.go).
func signins(d Deps, st *state) [][2]string {
	out, due, fine, fal := signinAlerts(d, st)
	more, open := signinCards(d, st, due, fine, fal)
	for i, a := range out {
		if id := open[a[0]]; id != "" { // Crius posts no second NEED-OWNER for it
			out[i][1] += "; owner queue card " + id + " is open"
		}
	}
	return append(out, more...)
}

// signinAlerts are the alerts of signins, the rows whose sign-in alerts (due: past the second-failure rule), and the
// accounts whose card is to close (fine: OK, or off accounts.toml) with why, for signinCards.
func signinAlerts(d Deps, st *state) (out [][2]string, due []SigninRow, fine map[string]string, fal falconSeen) {
	fine = map[string]string{}
	day := d.Now.Format("2006-01-02")
	if st.Signin == nil {
		st.Signin = map[string]string{}
	}
	for k, on := range st.Signin {
		if on != day {
			delete(st.Signin, k)
		}
	}
	raise := func(key, text string) {
		if st.Signin[key] == day {
			return
		}
		st.Signin[key] = day
		out = append(out, [2]string{key, text})
	}
	w := Signins(SigninReads{Status: d.Signin, Login: d.Login, Spool: d.Spool}, d.Home, d.Now)
	loc := d.Now.Location()
	// failed counts a read that failed this run; it gives "" while the read has failed fewer than lookMisses runs in a
	// row (its alert waits a run), else the count to name. A read not failed this run drops out, so its count starts again.
	miss := newMisses(st.SigninMiss)
	fresh := false // a read failed this run for the first time(s): a week UNKNOWN may be only that
	failed := func(key string) string {
		n, due := miss.fail(key)
		if !due {
			fresh = true
			return ""
		}
		return fmt.Sprintf(" (%d reads in a row)", n)
	}
	for _, r := range w.Rows {
		if r.OffList {
			fine[r.Name] = noLongerWatched
			continue
		}
		if r.State == SigninUnread {
			n := failed("status:" + r.Name)
			if n == "" {
				continue
			}
			r.Why += n
		}
		if r.State != SigninOK {
			raise("signin:"+r.Name+":"+r.State, r.alert(loc))
			due = append(due, r)
		} else {
			fine[r.Name] = "the sign-in is OK again"
		}
	}
	for _, h := range slices.Sorted(maps.Keys(w.Unread)) {
		if n := failed("spool:" + h); n != "" {
			raise("week-unread:"+h, fmt.Sprintf("week samples UNREAD %s%s: %s; the weekly limit of a login used there may not be seen. Check by hand: %s",
				h, n, w.Unread[h], spoolShell(h)))
		}
	}
	for _, r := range w.Rows {
		if r.loginFailed {
			failed("login:" + r.Name)
		}
	}
	for _, g := range weekGroups(w.Rows) {
		if !slices.ContainsFunc(g, func(r SigninRow) bool { return !r.OffList }) {
			continue
		}
		if g[0].Week == WeekUnknown && fresh {
			continue
		}
		if g[0].Week != WeekOK {
			id := g[0].Login
			if id == "" {
				id = "row " + g[0].Name
			}
			raise("week:"+id+":"+g[0].Week, weekAlert(g, loc))
		}
	}
	fal = falconAlerts(d, raise, failed) // after the week check: a hub not read is no reason to hold a week UNKNOWN
	st.SigninMiss = miss.counts()
	return out, due, fine, fal
}

// signCard is the owner-queue row wakewatch last opened or found for an account's sign-in state.
type signCard struct{ State, ID string }

// cardFrom is who the sign-in cards are from.
const cardFrom = "crius:wakewatch"

// queueList reads the owner queue (a test gives a read that fails after reading the rows).
var queueList = ownerqueue.List

// cardHead opens the title of an account's card for a state, "" for a state with no card: only a renewal (WARN,
// EXPIRED) is the owner's to do; UNKNOWN and UNREAD wake Crius only. The queue's rows are matched by it, so the queue
// decides which card is open, never wakewatch.json alone (review of a6b3c4e5, P2-1: a state save that failed opened a
// second card).
func cardHead(name, state string) string {
	switch state {
	case SigninWarn:
		return "Renew the " + name + " sign-in before "
	case SigninExpired:
		return "Renew the " + name + " sign-in: it ended"
	}
	return ""
}

// isCard says row is a sign-in card of account name, in any state.
func isCard(row ownerqueue.Row, name string) bool {
	return row.From == cardFrom && (strings.HasPrefix(row.Title, cardHead(name, SigninWarn)) ||
		strings.HasPrefix(row.Title, cardHead(name, SigninExpired)))
}

// noLongerWatched closes the card of an account off accounts.toml or no longer in Accounts.
const noLongerWatched = "account no longer watched"

// signinCards keeps one owner-queue card per account whose sign-in needs renewing (due, WARN or EXPIRED), so the owner
// sees it without Crius. The open cards are read from the queue on each run: a card open for the account's state is
// kept; WARN to EXPIRED closes the open card and opens a new one; an account OK again or off accounts.toml (fine), or no
// longer in Accounts, has its open cards closed. Any other state (UNKNOWN, UNREAD: a box off at night) neither opens nor
// closes a card and leaves st.SigninCards as it is. A card the owner answered (st.SigninCards names it) is not opened
// again while its state lasts. A queue never set up is passed over, as queueAsks does; any other failure is said once a
// day, and a read that gave the rows with an error (a Repeat row's tell could not be saved) still keeps the cards.
// opened is the open card of each due alert key ("signin:<account>:<state>"), for the wake to name. Falcon's failing
// sources get their cards from the same queue read (falconCards); the sweep of cards no account owns leaves them.
func signinCards(d Deps, st *state, due []SigninRow, fine map[string]string, fal falconSeen) (out [][2]string, opened map[string]string) {
	if st.SigninCards == nil {
		st.SigninCards = map[string]signCard{}
	}
	opened = map[string]string{}
	fail := func(err error) ([][2]string, map[string]string) {
		day := d.Now.Format("2006-01-02")
		if st.Signin["signin-card:failed"] != day {
			st.Signin["signin-card:failed"] = day
			out = append(out, [2]string{"signin-card:failed", "wakewatch could not keep the renew card in the owner queue: " + err.Error()})
		}
		return out, opened
	}
	q, err := queueList(d.Home, d.Now)
	if errors.Is(err, ownerqueue.ErrNotSetUp) {
		return nil, opened
	}
	if err != nil && q == nil {
		return fail(err)
	}
	if err != nil {
		fail(err)
	}
	open := func(name string) []ownerqueue.Row {
		var out []ownerqueue.Row
		for _, r := range q.Rows {
			if r.State == ownerqueue.Open && isCard(r, name) {
				out = append(out, r)
			}
		}
		return out
	}
	for n, why := range fine {
		for _, c := range open(n) {
			if err := closeCard(d, c.ID, why); err != nil {
				return fail(err)
			}
		}
		delete(st.SigninCards, n)
	}
	for _, c := range q.Rows {
		if c.State == ownerqueue.Open && c.From == cardFrom && !isFalcon(c) && !slices.ContainsFunc(Accounts, func(a Account) bool { return isCard(c, a.Name) }) {
			if err := closeCard(d, c.ID, noLongerWatched); err != nil {
				return fail(err)
			}
		}
	}
	for _, r := range due {
		head := cardHead(r.Name, r.State)
		if head == "" {
			continue
		}
		kept := false
		for _, c := range open(r.Name) {
			if strings.HasPrefix(c.Title, head) {
				kept = true
				st.SigninCards[r.Name] = signCard{r.State, c.ID}
				opened["signin:"+r.Name+":"+r.State] = c.ID
				continue
			}
			if err := closeCard(d, c.ID, "the sign-in is "+r.State+" now: a new card replaces this one"); err != nil {
				return fail(err)
			}
		}
		if c, ok := st.SigninCards[r.Name]; kept || ok && c.State == r.State {
			continue // open, or answered by the owner while this state lasts
		}
		id, err := ownerqueue.Add(d.Home, d.Now, r.card(d.Now.Location()))
		if err != nil {
			return fail(err)
		}
		st.SigninCards[r.Name] = signCard{r.State, id}
		opened["signin:"+r.Name+":"+r.State] = id
	}
	if err := falconCards(d, st, q, fal, opened); err != nil {
		return fail(err)
	}
	return out, opened
}

// closeCard answers card id for wakewatch. A card no longer open when Answer runs (the owner answered it after the
// queue was read: List and Answer are two locks) is closed already, so that is no failure.
func closeCard(d Deps, id, why string) error {
	err := ownerqueue.Answer(d.Home, d.Now, id, why, cardFrom)
	if err == nil {
		return nil
	}
	q, lerr := ownerqueue.List(d.Home, d.Now)
	if lerr == nil && slices.ContainsFunc(q.Rows, func(r ownerqueue.Row) bool { return r.ID == id && r.State != ownerqueue.Open }) {
		return nil
	}
	return err
}

// card is the owner-queue row of a sign-in to renew (WARN, EXPIRED): the renew command, and which sessions stop.
func (r SigninRow) card(loc *time.Location) ownerqueue.Row {
	c := ownerqueue.Row{From: cardFrom, Do: r.Renew(), Title: cardHead(r.Name, r.State)}
	if r.State == SigninWarn {
		end := r.End.In(loc).Format("2006-01-02 15:04")
		c.Title += end
		c.Why = "every session on " + r.where() + " stops at " + end + " (" + r.Why + ")"
	} else {
		c.Why = "every session on " + r.where() + " has stopped: " + r.Why
	}
	return c
}

// SigninAlerts is a dry run of the sign-in and week alerts: what a run would raise now from a fresh state (nothing
// said today yet), sent nowhere and saved nowhere. It reads lookMisses times, so a read that keeps failing is said, as
// the live runs say it, never held back as "0 alerts".
func SigninAlerts(d Deps) []string {
	var out []string
	st := &state{}
	for range lookMisses {
		as, _, _, _ := signinAlerts(d, st) // no cards: the dry run changes nothing
		for _, a := range as {
			out = append(out, a[1])
		}
	}
	return out
}

// weekGroups puts the rows of one login together, in the order of Accounts; a row whose login is not known is a group
// of its own.
func weekGroups(rows []SigninRow) [][]SigninRow {
	var out [][]SigninRow
	at := map[string]int{}
	for _, r := range rows {
		if i, ok := at[r.Login]; ok && r.Login != "" {
			out[i] = append(out[i], r)
			continue
		}
		at[r.Login] = len(out)
		out = append(out, []SigninRow{r})
	}
	return out
}

func weekAlert(g []SigninRow, loc *time.Location) string {
	r := g[0]
	var dirs []string
	for _, x := range g {
		dirs = append(dirs, x.where())
	}
	if r.Login == "" {
		return fmt.Sprintf("week UNKNOWN %s (%s): %s. Check by hand on that machine: the login in its .claude.json, and a tab's statusline", r.Name, r.where(), r.WeekWhy)
	}
	head := "week " + r.Week + " " + r.LoginName
	if r.LoginName != "login "+r.Login {
		head += " (login " + r.Login + ")"
	}
	on := "; its dirs: " + strings.Join(dirs, ", ")
	reset := r.WeekReset.In(loc).Format("2006-01-02 15:04")
	switch r.Week {
	case WeekLimit:
		return fmt.Sprintf("%s: %v%% of its week used, blocked until %s; every session on it waits until then%s. Move its tabs to an account under %d%%: crius-spawn -move <project> <role>",
			head, r.WeekPct, reset, on, quota.Limit)
	case WeekNear:
		return fmt.Sprintf("%s: %v%% of its week used, resets %s; at 100%% every session on it waits for the reset%s. New launches pick an account under %d%% (crius-spawn)",
			head, r.WeekPct, reset, on, quota.Limit)
	default:
		return fmt.Sprintf("%s: %s%s. Its weekly state is not known: look at a tab's statusline on it", head, r.WeekWhy, on)
	}
}

// t3Source names the store's T3 samples (quota.T3Lines) where a spool read would name a machine.
const t3Source = "mac T3 samples"

// spoolShell is the command that shows a machine's newest spool lines by hand.
func spoolShell(host string) string {
	const tail = "tail -n 3 ~/.crius/spool/quota.jsonl"
	if host == t3Source {
		return "sqlite3 \"file:$HOME/.crius/state/record.db?mode=ro\" \"select max(ts) from quota where sample_kind = 't3'\""
	}
	r, ok := Remotes[host]
	if !ok {
		return tail
	}
	t := ""
	if r.Target != "" {
		t = r.Target + " "
	}
	return r.SSH + " " + t + "'" + tail + "'"
}

func (r SigninRow) alert(loc *time.Location) string {
	head := fmt.Sprintf("sign-in %s %s (%s)", r.State, r.Name, r.where())
	switch r.State {
	case SigninWarn:
		return fmt.Sprintf("%s ends %s (%s); every session on it stops then. Renew: %s", head, r.End.In(loc).Format("2006-01-02 15:04"), r.Why, r.Renew())
	case SigninExpired:
		return fmt.Sprintf("%s: %s; sessions on it stop. Renew: %s", head, r.Why, r.Renew())
	default: // UNKNOWN, UNREAD
		return fmt.Sprintf("%s: %s. Check by hand: %s", head, r.Why, r.Shell("status", false))
	}
}

// SigninTable is the morning view: each account, its sign-in end and state, its login's week, and for one not OK what
// to do.
func SigninTable(w SigninWatch, loc *time.Location) string {
	var b strings.Builder
	t := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "ACCOUNT\tWHERE\tENDS\tSTATE\tLOGIN\tWEEK\tRESETS\tNOTE")
	for _, r := range w.Rows {
		end := "-"
		if !r.End.IsZero() {
			end = r.End.In(loc).Format("2006-01-02 15:04")
		}
		note := r.Why
		if r.State == SigninOK {
			note += "; WARN from " + r.End.Add(-signinAhead).In(loc).Format("2006-01-02 15:04")
		}
		if r.OffList {
			note = "not in accounts.toml: not watched, no alert; " + note
		}
		login, week, reset := "-", r.Week, "-"
		if r.LoginName != "" {
			login = r.LoginName
		}
		if r.Week != WeekUnknown {
			week = fmt.Sprintf("%v%% %s", r.WeekPct, r.Week)
		}
		if !r.WeekReset.IsZero() {
			reset = r.WeekReset.In(loc).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s; week: %s\n", r.Name, r.where(), end, r.State, login, week, reset, note, r.WeekWhy)
	}
	t.Flush()
	for _, h := range slices.Sorted(maps.Keys(w.Unread)) {
		fmt.Fprintf(&b, "spool unread %s: %s; check: %s\n", h, w.Unread[h], spoolShell(h))
	}
	for _, h := range slices.Sorted(maps.Keys(w.CopyErr)) {
		fmt.Fprintf(&b, "spool %s: copy for Pick NOT written: %s\n", h, w.CopyErr[h])
	}
	for _, h := range slices.Sorted(maps.Keys(w.Bad)) {
		fmt.Fprintf(&b, "spool %s: %d lines not JSON, skipped\n", h, w.Bad[h])
	}
	for _, r := range w.Rows {
		if r.OffList {
			continue
		}
		switch r.State {
		case SigninWarn, SigninExpired:
			fmt.Fprintf(&b, "renew %s: %s\n", r.Name, r.Renew())
		case SigninUnknown, SigninUnread:
			fmt.Fprintf(&b, "check %s: %s\n", r.Name, r.Shell("status", false))
		}
	}
	return b.String()
}

// sinceReset adds to each row whose week reset with no sample since what the Mac store shows of its login since the reset
// (12-06 00:14: max3 read "no sample since", and nothing in the store had run on it). It never says "nothing ran": the
// week is spent on other machines, by runs on no known login and on claude.ai too, and none of those is read (reviews of
// 92e2681 and 8f6b3af found a false "near 0%" through each). quota.NewestRequests is read only when such a row exists.
func sinceReset(w SigninWatch, home string) {
	var since time.Time
	for _, r := range w.Rows {
		if !r.ended.IsZero() && (since.IsZero() || r.ended.Before(since)) {
			since = r.ended
		}
	}
	if since.IsZero() {
		return
	}
	newest, err := quota.NewestRequests(home, since)
	if newest == nil && err == nil { // no store: nothing to say
		return
	}
	ran := func(t, ended time.Time) bool { return !t.IsZero() && !t.Before(ended) }
	for i := range w.Rows {
		r := &w.Rows[i]
		switch {
		case r.ended.IsZero():
		case err != nil: // the row is not known and alerts: it carries the failed read (review of e63ffbf)
			r.WeekWhy += "; the Mac store's requests could not be read: " + err.Error()
		case ran(newest[r.Login], r.ended):
			r.WeekWhy += "; a request ran on it since (" + newest[r.Login].Local().Format("01-02 15:04") + ")"
		case ran(newest[""], r.ended):
			r.WeekWhy += "; no Mac request named it since, but a run on no known login came at " + newest[""].Local().Format("01-02 15:04") +
				" (other machines and claude.ai are not read)"
		default:
			r.WeekWhy += "; no request on it in the Mac store since (other machines and claude.ai are not read)"
		}
	}
}
