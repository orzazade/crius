// Package wakewatch tells the owner when Crius missed a wake: a lead's DONE, NEED or ASK to Crius, or any line to it
// that asks for a fresh restart (READY-RESTART or CLEAR-READY, store.RestartWord), with no crius:lead line after it on
// the same bus for 20 min, a lead tab waiting on a question or dialog for 10 min, or any
// tab of a team idle for 10 min (noting when its last reply asks for a fresh restart), a lead tab idle an hour whatever runs in
// its background and watched or not, the
// Mac short of disk or deep in swap, and a tool the team needs (cmux, gh, az, bun, docker) that fails or does not answer, and a lead still in the same session
// 20 min after its DONE, a bus log no waiter of Crius's covers for 10 min, and a Max account whose sign-in ends in
// under 4 days, has ended, or cannot be read (signin.go, once per account and day). When ~/.crius/wakewatch-projects exists, only the projects it names are watched.
// It runs as its own launchd job, outside
// any chat, and wakes Crius by typing one line into Crius's own tab (when it cannot, the line goes on crius.log as an
// ALERT, which Crius's waiter wakes on): Crius then acts, and sends the owner a push
// notification when the owner is needed (owner 10-21 23:5x: no Telegram). Like the watchdog it imports nothing from
// the ingest or the store.
package wakewatch

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/orzazade/crius/internal/goal"
	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/quota"
	"github.com/orzazade/crius/internal/redact"
	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/watchdog"
)

const (
	wakeAfter   = 20 * time.Minute
	screenAfter = 10 * time.Minute
	idleAfter   = 10 * time.Minute // any tab of a team, lead or not (owner, ORDER 10-22 13:13)
	leadAfter   = time.Hour        // a lead tab, whatever runs in its background and watched or not (Crius 11-01 00:04)
	window      = 12 * time.Hour   // older lines are history: a first run must not wake Crius for them
	resend      = 20 * time.Minute // an item still open wakes Crius again, never more often
	minFreeGB   = 20               // less free disk than this wakes Crius
	diskDropGB  = 2                // a disk alarm wakes Crius again after this much more is gone (owner GO 10-25)
	diskResend  = 2 * time.Hour    // or after this long; it clears once disk is diskDropGB over the line
	maxSwapGB   = 26               // more swap in use than this wakes Crius
	waiterAfter = 10 * time.Minute // a bus log no waiter covers this long wakes Crius; one 5 min run is Crius re-arming
	MaxLine     = 500

	Prefix        = "WAKEWATCH: "
	CriusTitle    = "crius" // the cmux title of Crius's own tab: waiting() skips it, and alerts are typed into it
	screensFailed = "screens-failed"
)

// wakeTypes ask Crius to act, as does a restart request in a line of any type (store.RestartWord); replyTypes from
// crius:lead show it woke.
var (
	wakeTypes  = map[string]bool{"DONE": true, "NEED": true, "ASK": true}
	replyTypes = map[string]bool{"ORDER": true, "ANSWER": true, "VERIFIED": true, "ACK": true, "INFO": true, "GO": true, "OWNER": true}
	lineRe     = regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d:\d\dZ?) ([A-Z][A-Z-]*) (\S+)(?: -> (.*?))? — `)
	// A Claude Code permission or choice dialog: a numbered option under the cursor. Its spaces are plain: the idle input
	// box draws "❯" and a no-break space, so a draft there that starts with "1." is no dialog (review r2 of X5).
	dialogRe = regexp.MustCompile(`(?m)^\s*❯\s*1\.\s`)
	// The input box's top border carries the session name: "──── quotes: lead ─".
	borderRe = regexp.MustCompile(`^─+(?: (.+?) ─+)?$`)
	// A session name: "quotes: lead", "quotes · p6", or "quotes · p6 · max2" on a picked Max account.
	sessionRe = regexp.MustCompile(`^([A-Za-z0-9][\w.-]*)\s*[:·]\s*([\w.-]+)(?:\s*·\s*[\w.-]+)?$`)
	// Under the input box: background shells, monitors, tasks or agents still running.
	jobsRe = regexp.MustCompile(`\b\d+ (?:shells?|monitors?|background tasks?|agents?)\b|(?m)^\s*◯ `)
	// The quota guard's pause NEED: its project and, for a pause per account, the roles it paused. The whole-team one
	// puts the accounts' shares, "(max1 91%, max2 92%)", before the ";".
	pauseRe = regexp.MustCompile(`reached (\S+)'s pause at \d+%(?: \([^)]*\))?; (?:PAUSE posted to ([^;.]+))?`)
)

// Screen is one tab. Err is set when its read failed; Text is then empty. ID is cmux's surface id (a UUID), which a
// session in the tab has as CMUX_SURFACE_ID: crius-hook's state file names it.
type Screen struct{ Surface, ID, Title, Text, Err string }

type Deps struct {
	Home    string
	Now     time.Time
	Screens func() ([]Screen, error)
	// Reread reads one tab as deep as the owner-click run does (Screens reads 30 lines; a tall dialog needs more).
	Reread func(surface string) (string, error)
	Send   func(text string) error
	// HandedOver says a Send error still hands the text to the outbox: stored to be typed later, or set aside after
	// it may have gone. nil: no error does.
	HandedOver func(err error) bool
	Resources  func() (freeDiskGB, swapUsedGB float64, err error)
	Load       func() (float64, error) // the 1-minute load average
	Tools      func() map[string]error // each tool the team needs, and why it failed or did not answer (nil: fine)
	Sessions   func() ([]Session, error)
	Workspaces func() ([]Workspace, error)
	States     func() ([]sessionstate.State, error) // crius-hook's file of each session (package sessionstate)
	// Restore gives, for each record of a Claude that cmux keeps to restore a tab after a restart (its resume binding and
	// its restore record), the config folder it restores in, "" when it sets none; none when the tab keeps no Claude.
	Restore func(surface string) (configs []string, err error)
	// Waiters gives the bus logs (absolute paths) that Crius's live bus waiters cover: each team-wait.sh process run
	// with --mode crius, by the logs it names and every *.log in its --watch-dir.
	Waiters func() (logs []string, err error)
	// Typed says whether a tab's input box (surface:N) holds typed text, not grey placeholder text: cmux send refuses such a
	// tab, so a lead's message to it is lost (Crius 11-02 02:19).
	Typed func(surface string) (bool, error)
	// Procs lists every process: its pid, its parent's, its command line and when it started (rearm, the T3 idle check).
	Procs func() ([]Proc, error)
	// SendTab types text into the tab of that title (a role's tab, not Crius's).
	SendTab func(title, text string) error
	// Boot is when the machine last booted (kern.boottime; rigDown).
	Boot func() (time.Time, error)
	// Claudes lists every running claude process with the environment it was started with (paid).
	Claudes func() ([]Claude, error)
	// Thread reads one T3 Code thread (t3Idle).
	Thread func(id string) (T3Thread, error)
	// RemoteThread reads one T3 Code thread on another machine (a host of Remotes) through that machine's own t3 (t3Idle).
	RemoteThread func(host, id string) (T3Thread, error)
	// RemoteProcs lists every process on another machine (a host of Remotes), each with the T3 thread its environment names
	// (Proc.Thread): what holds a box thread on ⏳ runs there, where the Mac's process list does not reach (t3Idle).
	RemoteProcs func(host string) ([]Proc, error)
	// Signin gives `claude auth status` (JSON) of one Max account, read on its own machine (signin.go).
	Signin func(a Account) ([]byte, error)
	// Login gives the login of one Max account's config dir (quota.LoginOf; LoginRemote on another machine).
	Login func(a Account) (string, error)
	// Spool gives one machine's statusline quota spool (quota.jsonl lines), nil when it keeps none (signin.go).
	Spool func(host string) ([]byte, error)
	// Falcon gives the Falcon hub's GET /sources (each poll source's health) read with Crius's own hub token (falcon.go).
	Falcon func() ([]byte, error)
	// LastCommit gives when repo's newest commit on a local branch was made, at or before until; zero when it has none
	// (bets.go).
	LastCommit func(repo string, until time.Time) (time.Time, error)
	// BetRemote reads, in one call to a box of Remotes, what the bet check needs of a bet whose live bus is there
	// (bets.go).
	BetRemote func(host string, r BetRead) (BetFound, error)
}

// ErrTabGone marks a Restore of a surface id cmux has no tab for (it answers not_found): the tab was closed, so it keeps
// no restore record to check (crius:lead 11-10).
var ErrTabGone = errors.New("cmux has no tab with that surface id")

// Proc is one process as ps lists it.
type Proc struct {
	PID, PPID int
	Command   string
	Start     time.Time // when it started, to the second; zero when not known
	CPU       time.Duration
	// Thread is the T3 Code thread named by T3CODE_THREAD_ID in its environment: read only on a box (RemoteProcs), where
	// T3 starts each thread's claude with it and the claude's children inherit it.
	Thread string
	// EnvUnread: on a box, its environment could not be read, so Thread says nothing of it (BoxProcs).
	EnvUnread bool
}

// Workspace is one cmux workspace: Named is false while it shows a default title, and Color is "" when none is set.
type Workspace struct {
	Ref, Title string
	Named      bool
	Color      string
}

// Session is a live Claude Code session: its name ("quotes: lead"), id and the pid of its Claude.
type Session struct {
	Name, ID string
	PID      int
	Status   string // as Claude Code writes it: "busy" in a turn, "idle", "waiting" on a prompt; "" when not written
}

type seenScreen struct {
	Hash  string
	Since time.Time
	Idle  bool // its idle alert is raised; a bus line from it lowers it, so the next idle spell alerts again
}

type state struct {
	Alerted map[string]time.Time // key -> when last typed, or posted on crius.log when typing failed
	// Typed: bus lines (and wrong-folder wakes) typed into Crius's tab, by key, and when; never typed again (Crius 10-29: an open DONE was typed
	// every 20 min). Kept past the window a line can wake in, so a line that drops out for a run stays typed.
	Typed       map[string]time.Time
	Screens     map[string]seenScreen
	SendFailing bool
	Views       map[string][2]string // check -> what the screen and crius-hook's state said on the last run
	HookLog     int64                // how much of crius-hook.log was already reported
	Disk        diskAlarm            // the last disk alarm sent; zero once disk is back over the line
	Unwaited    map[string]waitGap   // project -> its bus log's gap with no waiter, while it lasts
	BusSizes    map[string]int64     // project -> its bus log's size when the waiter check last looked: a gap seen now began after it
	Roles       map[string]roleSeen  // <project>.<role> -> when its session was last seen live (deadRoles)
	RolesAt     time.Time            // when deadRoles last looked at every role: a role started after it may have died unseen
	Waits       map[string]roleWait  // <project>.<role> -> its session's team-wait waiter (rearm)
	Rig         map[string]string    // project -> the down rig services last said to its leads (rigDown)
	RigBoot     map[string]time.Time // project -> the boot rigDown last looked at for it: a newer one is a boot since
	TabsGone    map[string]bool      // surface ids cmux has no tab for, said once in wakewatch-state.log while they stay gone (wrongFolder)
	Signin      map[string]string    // sign-in alert key (account and state) -> the day it was raised (signin.go)
	SigninCards map[string]signCard  // account, or falcon:<source> -> its sign-in card last opened or found; the queue says which is open (signin.go, falcon.go)
	SigninMiss  map[string]int       // read (status:<account>, login:<account>, spool:<host>, falcon:hub) -> runs in a row it failed (signin.go)
	LookMiss    map[string]int       // failed-look alert key -> runs in a row it was raised (looks.go)
	T3Spells    map[string]t3Spell   // "<project:role> <thread>" of each T3 builder -> its idle stretch (t3builder.go)
	T3Builders  []string             // the builders last named (knownBuilders)
	T3NoNames   int                  // runs in a row the list named none though it did before
	Twins       map[string]int       // role and pids of a role with two live claudes -> runs in a row seen (twins.go)
}

// waitGap is when a bus log was first seen with no waiter, and whether that gap was said to Crius. From is the log's size
// at the run before it (0: not known, the whole log): the waiter may have left at any time after that run.
type waitGap struct {
	Since time.Time
	From  int64
	Said  bool
}

// diskAlarm is when the last disk alarm went out and how much disk was free then.
type diskAlarm struct {
	At     time.Time
	FreeGB float64
}

// Run checks every bus log and every tab once and sends each alert that is new, or still open 20 min after it was
// last sent, as one line. A line that cannot be typed goes on crius.log as an ALERT instead, and the first failure in a
// row also says why there.
func Run(d Deps) error {
	path := filepath.Join(d.Home, "state", "wakewatch.json")
	st := state{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			// Starting afresh can repeat an alert; stopping at the bad file would silence every later one.
			st = state{}
			if err := watchdog.Post(d.Home, d.Now, fmt.Sprintf("wakewatch state %s was unreadable (%v); started afresh", path, err)); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if st.Alerted == nil {
		st.Alerted = map[string]time.Time{}
	}
	if st.Screens == nil {
		st.Screens = map[string]seenScreen{}
	}
	if st.Typed == nil {
		st.Typed = map[string]time.Time{}
	}
	if st.Roles == nil {
		st.Roles = map[string]roleSeen{}
	}
	if st.Waits == nil {
		st.Waits = map[string]roleWait{}
	}
	if st.RigBoot == nil {
		st.RigBoot = map[string]time.Time{}
	}
	if st.Rig == nil {
		st.Rig = map[string]string{}
	}
	for k, at := range st.Typed {
		// a dead role's line stays raised as long as the role is dead, so its key goes only when the alert does (review P2-1);
		// so does a role's pair of live claudes
		// and a builder's idle stretch, whose key builderSpell and knownBuilders end
		// and a bet lead's stall or an unreadable bet, said once however long it lasts (bets.go)
		if d.Now.Sub(at) > window+resend && !strings.HasPrefix(k, "dead:") && !strings.HasPrefix(k, "stall:") && !strings.HasPrefix(k, "bet-unread:") && k != "bets-failed" && !strings.HasPrefix(k, "twins:") && !strings.HasPrefix(k, builderKeys) {
			delete(st.Typed, k)
		}
	}

	watch, alerts := watched(d.Home)
	park, pa := readParked(d.Home)
	alerts = append(alerts, pa...)
	m, err := missed(d.Home, d.Now, watch, park)
	if err != nil {
		return err
	}
	alerts = append(alerts, m...)
	oo, err := openOrders(d.Home, d.Now, watch, park)
	if err != nil {
		return err
	}
	alerts = append(alerts, oo...)
	alerts = append(alerts, betStalls(d, st.Typed, park).alerts...)
	ss, sesErr := d.Sessions()
	alerts = append(alerts, paid(d, ss)...)
	alerts = append(alerts, twins(d, &st, ss, sesErr)...)
	hv, ha := readHooks(d, st.Views, ss, sesErr)
	alerts = append(alerts, ha...)
	tabsGone := st.TabsGone
	alerts = append(alerts, wrongFolder(d, &st, hv)...)
	alerts = append(alerts, deadRoles(d, &st, ss, sesErr, watch, park)...)
	sp, prompted := stuckPrompts(d)
	alerts = append(alerts, sp...)
	var sa screenAsks // what lead tabs and T3 threads ask the owner, put in the queue once below
	alerts = append(alerts, t3Idle(d, &st, ss, sesErr, watch, park, prompted, &sa)...)
	screens, scrErr := d.Screens()
	alerts = append(alerts, rearm(d, &st, ss, sesErr, screens, scrErr, watch, park)...)
	alerts = append(alerts, rigDown(d, &st, ss, sesErr, watch, park)...)
	if err := scrErr; CmuxClosed(err) {
		// cmux closed is a state, not a failed look: told once when a role lives in it (cmuxclosed.go)
		// not blind: the tabs are known to be none (review of 5f2527c, P1-4: blind kept a dead role's line typed for the
		// whole close, so its next death said nothing)
		if gerr := CmuxGone(d.Home, d.Now); gerr != nil {
			alerts = append(alerts, [2]string{"cmux-closed", "wakewatch found cmux closed and failed to say so: " + gerr.Error()})
		}
	} else if err != nil {
		alerts = append(alerts, [2]string{screensFailed, "the tab check failed to look: " + err.Error()})
		hv.blind = true
	} else {
		if berr := CmuxBack(d.Home, d.Now); berr != nil {
			alerts = append(alerts, [2]string{"cmux-back", "wakewatch found cmux back and failed to say so: " + berr.Error()})
		}
		alerts = append(alerts, waiting(&st, d, watch, park, screens, hv, &sa)...)
	}
	// a thread's ask reaches the queue when the tabs cannot be read too (12-05: a box thread's ask never did)
	alerts = append(alerts, queueAsks(d, sa)...)
	alerts = append(alerts, resources(d, &st)...)
	alerts = append(alerts, load(d)...)
	alerts = append(alerts, tools(d)...)
	alerts = append(alerts, signins(d, &st)...)
	alerts = append(alerts, unwaited(d, &st, watch)...)
	alerts = append(alerts, unnamed(d, screens)...)
	alerts = append(alerts, hookLog(d.Home, &st)...)
	hv.finish()
	st.Views = hv.views
	if err := appendLines(filepath.Join(d.Home, "logs", "wakewatch-state.log"), hv.log); err != nil {
		st.Views = hv.prev // the log holds none of this run's lines: the next run logs them anew, a "gone" line too (OF6)
		st.TabsGone = tabsGone
		alerts = append(alerts, [2]string{"statelog-failed", "wakewatch could not write its screen-versus-state log: " + err.Error()})
	}

	held := holdLooks(&st, alerts) // a look that failed on this run only waits a run (looks.go)
	active := map[string]bool{}
	var sendErr error
	tried := false
	for _, a := range alerts {
		active[a[0]] = true
		if held[a[0]] {
			continue
		}
		if _, ok := st.Typed[a[0]]; ok {
			continue
		}
		if _, ok := st.Typed[a[0]+":typed"]; ok && strings.HasPrefix(a[0], "handed:") { // said with unsent text in its box
			continue
		}
		// The disk alarm is raised only when due (resources): the 20 min resend would hold back a 2 GB drop.
		if last, ok := st.Alerted[a[0]]; ok && d.Now.Sub(last) < resend && a[0] != "disk" {
			continue
		}
		// Send stores the line before it types it, so it gets every alert: one it holds is typed on a later run.
		tried = true
		text := Clean(a[1])
		err := d.Send(Prefix + text)
		if err != nil && sendErr == nil && !st.SendFailing {
			if err := watchdog.Post(d.Home, d.Now, "wakewatch cannot reach Crius's tab: "+err.Error()); err != nil {
				return err
			}
		}
		if err != nil {
			sendErr = err
		}
		if (strings.HasPrefix(a[0], "bus:") || strings.HasPrefix(a[0], "order:") || strings.HasPrefix(a[0], "folder:") || strings.HasPrefix(a[0], "restore:") || strings.HasPrefix(a[0], "handed:") || strings.HasPrefix(a[0], "dead:") || strings.HasPrefix(a[0], "waited:") || strings.HasPrefix(a[0], "t3idle:") || strings.HasPrefix(a[0], "prompt:") || strings.HasPrefix(a[0], "prompt-unread:") || strings.HasPrefix(a[0], "prompt-untold:") || strings.HasPrefix(a[0], "twins:") || strings.HasPrefix(a[0], "stall:") || strings.HasPrefix(a[0], "bet-unread:") || a[0] == "bets-failed") && (err == nil || d.HandedOver != nil && d.HandedOver(err)) {
			st.Typed[a[0]] = d.Now
		}
		// Crius's waiter wakes on a bus line: a wake that cannot be typed goes there, so none is lost (S2, 10-22).
		if err != nil {
			if err := watchdog.Post(d.Home, d.Now, text); err != nil {
				return err
			}
			if strings.HasPrefix(a[0], builderKeys) { // the bus line said it: a stretch is said once
				st.Typed[a[0]] = d.Now
			}
		}
		st.Alerted[a[0]] = d.Now
	}
	if tried { // a run with nothing to send says nothing about the tab: the streak goes on
		st.SendFailing = sendErr != nil
	}
	// A key goes once its alert is no longer raised (line answered or past the window, tab stopped asking, check
	// works again), so the same thing alerts at once when it comes back; a lasting one keeps its 20 min rhythm.
	for surface, s := range st.Screens {
		active[screenKey(surface, s.Hash)] = true
		if s.Idle {
			active[idleKey(surface, s.Hash)] = true
		}
	}
	if active[screensFailed] { // no tab was read: a tab already reported unreadable has not recovered
		for k := range st.Alerted {
			if strings.HasPrefix(k, "screen-failed:") {
				active[k] = true
			}
		}
	}
	for k := range st.Alerted {
		if !active[k] {
			delete(st.Alerted, k)
		}
	}
	// A wrong folder can clear and come back (review of item 8: a second restore on it was silent for 12 h): once a run
	// that saw the sessions finds it gone, it wakes Crius again when it returns.
	// The same for a tab's restore folder, once a run also read the tabs' restore records, and for a dead role, once a run
	// read every role: a resumed session that dies again wakes Crius again.
	// A handed-back line and the same line with unsent text in the box (":typed") are one: either keeps both, so a box
	// cleared, typed again or not checked says nothing new (review r2 of X10).
	for k := range st.Typed {
		base := strings.TrimSuffix(k, ":typed")
		kind, rest, _ := strings.Cut(base, ":")
		id, _, _ := strings.Cut(rest, ":")
		seen := kind == "folder" || kind == "twins" || kind == "bet-unread" || kind == "bets-failed" || kind == "stall" && !active["bets-failed"] && !active["bet-unread:"+id] || kind == "restore" && !active["restore-unread"] || kind == "dead" && !active["roles-failed"] || kind == "handed" && !active[screensFailed] && !active["screen-failed:"+rest[:max(0, strings.LastIndex(rest, ":"))]]
		if seen && !active[base] && !active[base+":typed"] && !hv.blind && !active["role-unread:"+id] {
			delete(st.Typed, k)
		}
	}
	if werr := saveState(path, st); werr != nil {
		// A held look's count lives in this state: unsaved, every run starts it at 1 again and never says it (review r2
		// P2-B). So the looks held this run are said here, with why.
		if len(held) > 0 {
			keys := slices.Sorted(maps.Keys(held))
			// cause first: the bus line is cut at 300 characters, and the keys can run long (folder paths)
			if perr := watchdog.Post(d.Home, d.Now, "wakewatch could not save its state ("+werr.Error()+
				"), so the failed looks it holds for a second run would never be said: "+strings.Join(keys, ", ")); perr != nil {
				return errors.Join(werr, sendErr, perr)
			}
		}
		return errors.Join(werr, sendErr)
	}
	return sendErr
}

// saveState writes the state to path through a temp file and a rename.
func saveState(path string, st state) error {
	b, _ := json.Marshal(st)
	tmp, err := os.CreateTemp(filepath.Dir(path), "wakewatch.json.")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// projects is the set of projects watched; nil watches every project.
type projects map[string]bool

func (p projects) has(project string) bool { return p == nil || p[strings.ToLower(project)] }

// watched reads home/wakewatch-projects: the project names (bus file names: quotes, crius), split by spaces, commas or
// lines, with # starting a comment, in any case (owner 10-22: only Quotes and Crius are watched). With no file every
// project is watched. A file that cannot be read or names no project would silence every team: it is an alert, and
// every project stays watched. A name with no bus file would silence its team: it is an alert too. A name with a colon
// (axi:api-split) is no project but a T3 builder (readBuilders).
func watched(home string) (projects, [][2]string) {
	path := filepath.Join(home, "wakewatch-projects")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, [][2]string{{"projects-failed", "the watched project list could not be read, so every project is watched: " + err.Error()}}
	}
	p := projects(names(b))
	maps.DeleteFunc(p, func(n string, _ bool) bool { return strings.Contains(n, ":") })
	if len(p) == 0 {
		return nil, [][2]string{{"projects-failed", path + " names no project, so every project is watched"}}
	}
	var out [][2]string
	for _, name := range slices.Sorted(maps.Keys(p)) {
		if _, err := os.Stat(filepath.Join(home, "bus", name+".log")); err != nil {
			out = append(out, [2]string{"projects-unknown:" + name, path + " names " + name + ", which has no bus file, so that team is not watched: " + err.Error()})
		}
	}
	return p, out
}

// names reads a list of names split by spaces, commas or lines, with # starting a comment, in lower case.
func names(b []byte) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		for _, name := range strings.FieldsFunc(line, func(c rune) bool { return c == ',' || unicode.IsSpace(c) }) {
			out[strings.ToLower(name)] = true
		}
	}
	return out
}

// parked is the set of roles ("quotes:p4") and whole projects ("quotes") Crius stopped on purpose.
type parked map[string]bool

// has says whether a tab's bus name or its project is parked.
func (p parked) has(who, team string) bool {
	return p[strings.ToLower(who)] || p[strings.ToLower(team)] || p[strings.ToLower(project(who))]
}

// readParked reads home/parked, a list as in wakewatch-projects (Crius 10-22 20:40: P4 parked, and Quotes pauses whole
// at 70% of the weekly quota): Crius adds a role or project when it parks it and removes it on resume. A parked tab
// wakes no one when idle or asking. Not a field in roles/*.json: crius-hook
// rewrites that file on every event. A file that cannot be read parks nothing and is an alert. A tab with no bus name
// whose title is one word ("✳ quotes") counts as the lead, so a parked quotes:lead quiets any such tab; a lead under
// another name (quotes:leader) is parked by that exact name.
func readParked(home string) (parked, [][2]string) {
	path := filepath.Join(home, "parked")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, [][2]string{{"parked-failed", "the parked list could not be read, so no role is parked: " + err.Error()}}
	}
	return names(b), nil
}

// project gives the project of a bus name ("quotes:lead" -> "quotes").
func project(who string) string {
	p, _, _ := strings.Cut(who, ":")
	return p
}

// answered says whether a wake line needs no reply on the bus (Crius 10-23 09:45): the digest's DONE is a report, and
// the quota guard's pause NEED is answered once Crius parked its project, or every role it paused when it names no tab
// left to stop by hand (a role it did not pause, or a tab with no role).
func answered(typ, from, line string, park parked) bool {
	if from == "crius:digest" && typ == "DONE" {
		return true
	}
	m := pauseRe.FindStringSubmatch(line)
	if from != "crius:ingest" || m == nil {
		return false
	}
	if park[strings.ToLower(m[1])] {
		return true
	}
	if m[2] == "" || strings.Contains(line, "; not paused, ") || !strings.Contains(line, "; 0 tabs with no role on it") {
		return false
	}
	for _, role := range strings.Split(m[2], ",") {
		if !park.has(strings.TrimSpace(role), "") {
			return false
		}
	}
	return true
}

// waitCursor reads Crius's bus waiter cursor (home/wait-cursor-all, written by team-wait.sh --mode crius through
// crius-wait): per log, the number of lines already handed to Crius, a tab, and the log's path under the real path of
// the bus folder. With no file nothing counts as delivered. A file that cannot be read or parsed is an alert, and then
// too nothing counts as delivered.
func waitCursor(home string) (map[string]int, [][2]string) {
	path := filepath.Join(home, "wait-cursor-all")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	bad := func(why string) (map[string]int, [][2]string) {
		return nil, [][2]string{{"wait-cursor-failed", path + " " + why + ", so lines Crius's waiter delivered may wake Crius again"}}
	}
	if err != nil {
		return bad("could not be read: " + err.Error())
	}
	cur := map[string]int{}
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		n, log, ok := strings.Cut(line, "\t")
		v, err := strconv.Atoi(n)
		if !ok || err != nil || v < 0 || !filepath.IsAbs(log) {
			return bad(fmt.Sprintf("has a line that is not <lines><tab><log path>: %q", line))
		}
		cur[log] = v
	}
	return cur, nil
}

// missed gives [key, text] for each wake line to Crius, 20 min to 12 h old, with no reply after it in its file (a
// crius:lead line of a reply type, or of any type sent to the asker), not answered otherwise, and not yet delivered by
// Crius's bus waiter (its cursor is past the line: Crius woke for it, and handles routine lines quietly by design).
func missed(home string, now time.Time, watch projects, park parked) ([][2]string, error) {
	// the cursor first: a log only grows, so a cursor read before it never names more lines than the log has
	cur, out := waitCursor(home)
	logs, err := filepath.Glob(filepath.Join(home, "bus", "*.log"))
	if err != nil {
		return nil, err
	}
	sort.Strings(logs)
	bus := filepath.Join(home, "bus")
	if cur != nil {
		if real, err := filepath.EvalSymlinks(bus); err == nil {
			bus = real
		}
	}
	for _, log := range logs {
		if !watch.has(strings.TrimSuffix(filepath.Base(log), ".log")) {
			continue
		}
		b, err := os.ReadFile(log)
		if err != nil {
			return nil, err
		}
		// Only whole lines: a last line with no newline may still be being written.
		text := string(b[:bytes.LastIndexByte(b, '\n')+1])
		lines := strings.Split(text, "\n")
		delivered := cur[filepath.Join(bus, filepath.Base(log))] // the waiter's count of whole lines, as wc -l
		if delivered > len(lines)-1 {
			out = append(out, [2]string{"wait-cursor-ahead:" + filepath.Base(log), fmt.Sprintf("Crius's waiter cursor (wait-cursor-all) says %d lines of %s were delivered, but it has %d: it was cut or replaced, so its lines count as not delivered", delivered, log, len(lines)-1)})
			delivered = 0
		}
		var open []string
		for i, line := range lines {
			m := lineRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			typ, from, to := m[2], m[3], m[4]
			if from == "crius:lead" && replyTypes[typ] {
				open = nil
				continue
			}
			// a crius:lead line to the asker, of any type, answers the asker's lines before it (a DECISION, Crius 10-30
			// 20:32: cortex's 16:40 DONE and 18:30 NEED, falcon's two 20:07 ASKs); here a copy (cc) or a line to the
			// whole team answers nothing (a reply type above still clears all), and Crius's own notes stay
			if from == "crius:lead" {
				team := strings.TrimSuffix(filepath.Base(log), ".log")
				open = slices.DeleteFunc(open, func(l string) bool {
					asker := lineRe.FindStringSubmatch(l)[3]
					return asker != "crius:lead" && addressed(to, asker, team)
				})
			}
			// An ALERT reports, it does not ask: wakewatch's own fallback ALERT quotes the missed line, restart word and
			// all (review of 32b68c3). Like CLEAR-READY before, only a line to Crius counts.
			restart := typ != "ALERT" && store.RestartWord(line) != ""
			if !wakeTypes[typ] && !restart || !toCrius(to) || answered(typ, from, line, park) || i < delivered {
				continue
			}
			// A team's line on another team's bus ("aitch:build" on crius.log) goes by the sender's team.
			if team, _, ok := strings.Cut(from, ":"); ok && !watch.has(team) {
				continue
			}
			at, err := lineTime(m[1], now)
			if err != nil {
				continue
			}
			if age := now.Sub(at); age > wakeAfter && age <= window {
				open = append(open, line)
			}
		}
		for _, line := range open {
			out = append(out, [2]string{"bus:" + hash(log+"\n"+line), filepath.Base(log) + ": " + line})
		}
	}
	return out, nil
}

// addressed says whether a line's main recipients name who: by name, or by the bare role on its own team's bus
// (bus-post's "-> lead" on cortex.log is cortex:lead), in any case. A copy answers nothing: the main recipients end at
// "(" or a "cc" word ("a (cc b)", "a, cc b", "a cc b"). Nor does a line to the whole team (x:all): it is no sign that
// one member's question was answered (review of 0f8aee6).
func addressed(to, who, team string) bool {
	main, _, _ := strings.Cut(to, "(")
	p, role, _ := strings.Cut(who, ":")
	for _, r := range recipients(main) {
		if strings.EqualFold(r, "cc") {
			break
		}
		if strings.EqualFold(r, who) || p == team && strings.EqualFold(r, role) {
			return true
		}
	}
	return false
}

func toCrius(to string) bool {
	return sentTo(to, "crius:lead") || sentTo(to, "crius")
}

// sentTo reports whether a line's recipients ("a, b", "a b" or "a (cc b)", as the bus grammar allows) name who.
func sentTo(to, who string) bool {
	for _, r := range recipients(to) {
		if r == who {
			return true
		}
	}
	return false
}

func recipients(to string) []string {
	return strings.FieldsFunc(to, func(c rune) bool { return c == ',' || c == ' ' || c == '(' || c == ')' })
}

// lineTime reads a bus stamp as of now: in the repeated summer-time hour, the later reading not after now (review of
// bb715a1).
func lineTime(s string, now time.Time) (time.Time, error) {
	return StampAt(s, time.Local, now)
}

// waiting gives [key, text] for each tab whose screen has waited on a question or dialog, unchanged, for 10 min, and
// for each idle tab: unchanged and with no bus line of its own for 10 min (a lead: an hour, also with background jobs or
// its team not watched), any role, unless the bus parks it
// (parkedOnBus) or it is a lead whose goal is done (finishedLeads). A screen counts as unchanged by
// what is above its input box: the status line below it holds a clock. A tab whose read failed is an alert of its own
// and keeps its place meanwhile (Run reports a failed read of all tabs). When a live session's crius-hook state names
// the tab, the screen and the state each say whether it asks, works or is idle; the mode file says which one decides.
func waiting(st *state, d Deps, watch projects, park parked, screens []Screen, hv *hooks, sa *screenAsks) [][2]string {
	var out [][2]string
	live := map[string]bool{}
	var done map[string]bool // read once, and only when a tab has been idle long enough to alert
	var unread map[string]string
	var leads map[string]bool
	var config error // projects.toml unread: no role is known to be a lead, so none is handed back (review round 2)
	finished := func(who string) bool {
		if done == nil {
			done, _, unread, leads, config = finishedLeads(d.Home)
		}
		return done[strings.ToLower(who)]
	}
	isLead := func(who string) bool {
		finished(who)
		return leads[strings.ToLower(who)]
	}
	for _, s := range screens {
		// A tab of a team not watched stays quiet. A dialog hides the named input box, and a tab that cannot be read
		// shows nothing: then the title's first word that starts with a letter or digit names the project (a lead tab
		// is titled "quotes"; a mark like "✳" may come first). A tab that cannot be read and has no such word still
		// alerts: nothing says whose it is.
		if s.Err != "" {
			hv.keep("tab:" + s.Surface) // unread, whatever its title now says: its pair stays as last seen (OF6)
		}
		name, _ := session(s.Text, s.Title)
		team := project(name)
		parkAs := name
		if name == "" {
			var words []string
			for _, w := range strings.Fields(strings.NewReplacer(":", " ", "·", " ").Replace(s.Title)) {
				if r, _ := utf8.DecodeRuneInString(w); unicode.IsLetter(r) || unicode.IsDigit(r) {
					words = append(words, w)
				}
			}
			if len(words) > 0 {
				team = words[0]
			}
			if len(words) == 1 { // "✳ quotes" is the lead's tab: a parked lead stays quiet (review round 13)
				parkAs = team + ":lead"
			}
		}
		// a team not watched raises no alert, but what its lead asks the owner still reaches the queue (live 10-30 18:27:
		// marketplace and upload-central, the request's own cases, are not watched)
		quiet := watch != nil && !watch.has(team)
		if quiet && s.Err != "" && team != "" {
			continue
		}
		if s.Err != "" {
			live[s.Surface] = true
			out = append(out, [2]string{"screen-failed:" + s.Surface, fmt.Sprintf("tab %q (%s) could not be read: %s", s.Title, s.Surface, s.Err)})
			continue
		}
		if s.Title == CriusTitle || park.has(parkAs, team) {
			continue
		}
		body, _, _ := split(s.Text)
		view := screenView(s.Text)
		if hs, ok := hv.surface[s.ID]; ok {
			view = hv.pick("tab:"+s.Surface, s.Title, view, stateView(hs, s.Text))
		}
		// Crius 11-01 22:09: quotes · backend-orders sat dead on an API error, unseen: a waiter shell kept it looking busy.
		// Said at once, and every 20 min while it stays so, whatever runs in its background or whether its team is watched;
		// a session of no team is no one's to restart (review of X5).
		if line, ok := apiStop(s.Text); ok && name != "" {
			out = append(out, [2]string{"stopped:" + s.Surface + ":" + hash(body), fmt.Sprintf("%s (tab %q, %s) STOPPED: its last turn ended on an API error: %s", name, s.Title, s.Surface, line)})
			continue
		}
		// Crius 11-01 00:04 (owner go): marketplace:lead sat idle 9 h after a ⏳ and cortex:lead after "recheck after
		// 15:15Z", each with bus waiters as background shells, which read as work; marketplace is not watched. A lead tab
		// idle an hour alerts whatever runs in its background and whether or not its team is watched.
		long := isLead(name) && (view == "busy" && background(s.Text) || quiet && view == "idle")
		if view == "busy" && !long {
			continue
		}
		if quiet { // its lead's ask reaches the queue here, before the hour rule's bus checks can skip the tab (review of U)
			live[s.Surface] = true
			h := hash(name + "\n" + body)
			if since := seenSince(st, d, s, h); isLead(name) && !dialogRe.MatchString(s.Text) && view != "busy" {
				sa.note(d, name, s.Surface+":"+h, body, since)
			}
			if !long {
				continue
			}
		}
		ask := view == "asks"
		var who string
		var restart string // the restart word the last reply holds
		var lastLine, unparked time.Time
		var w waitState
		if !ask {
			if who, _ = session(s.Text, s.Title); who == "" {
				continue
			}
			// a role closed on purpose (crius-spawn -close) is done, not idle, until another session takes it (crius:lead
			// 11-10 16:47: pilot-ac19 and pilot-ac27 flagged after their result), as in the dead-role check
			if closedOnPurpose(d.Home, who) {
				continue
			}
			restart = restartReady(body)
			var found bool
			var err error
			if lastLine, found, err = lastFrom(d.Home, who, "", d.Now); err != nil {
				live[s.Surface] = true
				out = append(out, [2]string{"screen-failed:" + s.Surface, fmt.Sprintf("tab %q (%s): idle check could not read its bus: %v", s.Title, s.Surface, err)})
				continue
			} else if !found {
				continue // no bus for this project: not a team Crius runs
			}
			var p bool
			if p, unparked, err = parkedOnBus(d.Home, who, d.Now); err != nil {
				live[s.Surface] = true
				out = append(out, [2]string{"screen-failed:" + s.Surface, fmt.Sprintf("tab %q (%s): idle check could not read its bus: %v", s.Title, s.Surface, err)})
				continue
			} else if p {
				continue // its idle spell starts afresh once a newer line unparks it
			}
			if w, err = waitOnBus(d.Home, who, d.Now); err != nil {
				live[s.Surface] = true
				out = append(out, [2]string{"screen-failed:" + s.Surface, fmt.Sprintf("tab %q (%s): idle check could not read its bus: %v", s.Title, s.Surface, err)})
				continue
			}
		}
		live[s.Surface] = true
		h := hash(name + "\n" + body) // another session in the same tab starts afresh
		seenSince(st, d, s, h)
		seen := st.Screens[s.Surface]
		if isLead(name) && !dialogRe.MatchString(s.Text) && view != "busy" && !quiet {
			sa.note(d, name, s.Surface+":"+h, body, seen.Since)
		}
		if seen.Since.Equal(d.Now) || w.silent { // a WAIT that runs still lets a lead's ask reach the owner queue (above)
			continue
		}
		if ask {
			if wait := d.Now.Sub(seen.Since); wait >= screenAfter && !ClickFlagged(d.Home, d.Now, s.Surface, func() (string, error) { return d.Reread(s.Surface) }) {
				out = append(out, [2]string{screenKey(s.Surface, h),
					fmt.Sprintf("tab %q (%s) waits on a question or dialog for %d min", s.Title, s.Surface, int(wait.Minutes()))})
			}
			continue
		}
		from := seen.Since
		if lastLine.After(from) {
			from = lastLine
		}
		if unparked.After(from) {
			from = unparked
		}
		if w.from.After(from) {
			from = w.from
		}
		after, running := idleAfter, "nothing running"
		if long {
			after = leadAfter
		}
		if view == "busy" {
			running = "only background jobs running (a waiter, an agent or a build)"
		}
		seen.Idle = d.Now.Sub(from) >= after && !finished(who)
		st.Screens[s.Surface] = seen
		if wait := d.Now.Sub(from); seen.Idle {
			text := fmt.Sprintf("%s (tab %q, %s) is idle: not working, %s, no bus line from it for %d min", who, s.Title, s.Surface, running, int(wait.Minutes()))
			if lastLine.IsZero() { // Quotes builders post as "P3": only the screen's age is known
				text = fmt.Sprintf("%s (tab %q, %s) is idle: not working, %s, screen unchanged for %d min, no bus line from %s", who, s.Title, s.Surface, running, int(wait.Minutes()), who)
			}
			if restart != "" {
				text += "; its screen says " + restart
			}
			if why, ok := unread[strings.ToLower(who)]; ok {
				text += "; not seen as finished: its " + why
			}
			if config != nil {
				text += "; projects.toml cannot be read (" + config.Error() + "), so no role is known to be a lead"
			}
			back, err := handedBack(d.Home, who, config != nil || leads[strings.ToLower(who)])
			if err != nil {
				out = append(out, [2]string{"screen-failed:" + s.Surface, fmt.Sprintf("tab %q (%s): idle check could not read its bus: %v", s.Title, s.Surface, err)})
				continue
			}
			// Said last, so a long error cannot cut off the rest; text that shows up after the once-said handed-back line
			// gets its own key, so it is said at once (review of X10)
			box, boxKey := "", h
			if typed, err := d.Typed(s.Surface); err != nil {
				box = "; its input box could not be checked: " + err.Error()
			} else if typed {
				box, boxKey = "; its input box holds unsent text, so every cmux send to it fails: clear it", h+":typed"
			}
			if back { // said once (Typed; again after window+resend if it stays so): the wait is its lead's to end
				out = append(out, [2]string{handedKey(s.Surface, boxKey), text + "; its newest line is a DONE and nothing gave it work since: give it the next item or park it (said once; again in 12 h if it stays so)" + box})
				continue
			}
			if w.once { // a WAIT that ran out is said once (Typed), not every 20 min
				out = append(out, [2]string{"waited:" + s.Surface + ":" + h, text + w.note + box})
				continue
			}
			out = append(out, [2]string{idleKey(s.Surface, h), text + box})
		}
	}
	for k := range st.Screens {
		if !live[k] {
			delete(st.Screens, k)
		}
	}
	sa.unread = config
	return out
}

// seenSince gives when the tab first showed the screen h, keeping it in st.
func seenSince(st *state, d Deps, s Screen, h string) time.Time {
	seen, ok := st.Screens[s.Surface]
	if !ok || seen.Hash != h {
		seen = seenScreen{Hash: h, Since: d.Now}
		st.Screens[s.Surface] = seen
	}
	return seen.Since
}

// screenAsks is what lead tabs ask the owner on screen this run (Crius 10-30 17:15: marketplace asked A1, A2 and "go"
// in its own tab, more than once, with no NEED-OWNER line): each screen unchanged for screenAfter whose last reply asks
// (ownerqueue.Asks). unread is why no tab was known to be a lead's, so none was read.
type screenAsks struct {
	asks   []ownerqueue.ScreenAsk
	unread error
}

func (sa *screenAsks) note(d Deps, lead, key, body string, since time.Time) {
	sa.noteReply(d, lead, key, lastReply(body), since)
}

// noteReply notes reply, a tab's or a T3 thread's last reply unchanged since since, when it asks the owner.
func (sa *screenAsks) noteReply(d Deps, lead, key, reply string, since time.Time) {
	if reply != "" && ownerqueue.Asks(reply) && d.Now.Sub(since) >= screenAfter {
		sa.asks = append(sa.asks, ownerqueue.ScreenAsk{Lead: lead, Key: key, Text: reply, Since: since,
			Project: plainName(d.Home, project(lead))})
	}
}

// queueAsks puts the screen asks in the owner queue (ownerqueue.SyncScreens); a queue that cannot take them is said, as
// any other failure to look, and so are lead tabs a set-up queue could not have read (review round 2 of 2bca850, P3-5).
// It runs on every run, so the asks it holds back are always the current ones.
func queueAsks(d Deps, sa screenAsks) [][2]string {
	_, err := ownerqueue.SyncScreens(d.Home, d.Now, sa.asks)
	switch {
	case err != nil && (len(sa.asks) > 0 || !errors.Is(err, ownerqueue.ErrNotSetUp)):
		return [][2]string{{"queue-failed", "wakewatch could not put a lead tab's or T3 thread's ask in the owner queue: " + err.Error()}}
	case err == nil && sa.unread != nil:
		return [][2]string{{"screen-asks-failed", "no lead tab was read for what it asks the owner: projects.toml cannot be read (" + sa.unread.Error() + ")"}}
	}
	return nil
}

// lastReply gives a screen's last reply: the "⏺" block nearest the bottom that is no notice, with that mark and the
// 2-cell indent taken off, up to the next "⏺" or "✻" line; with no "⏺" line in sight, a reply whose head has scrolled
// off, what is seen above its "✻ Worked for …" line (reviews of 2bca850: round 1, a long ask was never seen; round 2,
// nor one above that line). "" when that block is a tool call, and when what is seen holds a tool's "⎿" lines (the
// turn did not end on text; round 2: "⎿ Interrupted · What should Claude do instead?" read as an ask). A notice after the reply ("Background shell command didn't finish …") is passed
// over: the upload-central lead's ❓ sat above one (live tabs, 10-30 17:44).
func lastReply(body string) string {
	lines := strings.Split(body, "\n")
	end := len(lines)
	tail := true // below the reply's last line: blank lines and right-aligned notices
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if tail && sideNoticeRe.MatchString(lines[i]) {
			end = i
			continue
		}
		tail = tail && l == ""
		if strings.HasPrefix(l, "✻ ") {
			end = i
		}
		t, ok := strings.CutPrefix(l, "⏺ ")
		switch {
		case !ok:
			continue
		case noticeRe.MatchString(t):
			end = i
			continue
		case toolRe.MatchString(t):
			return ""
		}
		return unindent(append([]string{t}, lines[i+1:max(i+1, end)]...))
	}
	if slices.ContainsFunc(lines[:end], func(l string) bool {
		l = strings.TrimSpace(l)
		return strings.HasPrefix(l, "⏺") || strings.HasPrefix(l, "⎿")
	}) {
		return ""
	}
	return unindent(lines[:end])
}

// unindent joins a reply's lines with the 2-cell indent under its "⏺" taken off.
func unindent(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, strings.TrimPrefix(strings.TrimRight(l, " "), "  "))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var (
	// toolRe opens a "⏺" line that is a tool call: "Bash(…)", "Update(…)", "cmux-cua - click (MCP)(…)".
	toolRe = regexp.MustCompile(`^[\w.:-]+(?: - [\w.-]+)?(?: \(MCP\))?\(`)
	// noticeRe opens a "⏺" line the harness writes, not the lead: "Background command … completed", "Background shell
	// command didn't finish …", "Compacted while idle …".
	noticeRe = regexp.MustCompile(`^(?:Background (?:shell )?command\b|Compacted\b)`)
	// sideNoticeRe is a notice Claude Code draws right-aligned under the last reply, above the input box: "✔ Update
	// installed · restart to apply" (ThinkPad staffy:builder, 11-20 00:05). It is no line of the reply.
	sideNoticeRe = regexp.MustCompile(`^\s{20,}[✔✗✘⚠]\s`)
)

// plainName gives a project's plain name from projects.toml ("" when it has none or the file cannot be read: the row
// is then titled with its ask alone).
func plainName(home, project string) string {
	var c struct {
		Projects map[string]struct{ Name string }
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "projects.toml"), &c); err != nil {
		return ""
	}
	return c.Projects[project].Name
}

// finishedLeads gives the leads ("falcon:lead", as the role is named in leads=) of home/projects.toml whose GOAL block
// says Done: 100% (RULES 3.1). Falcon 10-30 drew IDLE alerts again and again after its goal was done: a finished lead
// has no work left to be idle on. A lead not found finished keeps its idle alert: a status file that is a git object
// (git:<repo>#<rev>:<path>), cannot be read or has no readable GOAL block, and a projects.toml that cannot be read.
// unread gives why a lead's GOAL block cannot be read, for its idle alert to say (Crius 10-30 15:33: appxite-map's
// "Done: 100% of phase 1" drew an IDLE every 20 min with no word why). leads gives every lead role, finished or not: a
// lead may have another name (axi = { leader }, crius = { build }). A lead whose GOAL Next starts with PARKED is in
// out and in parked: parked by the owner, it has no work to be idle on (Crius 10-30 23:19: axi:leader, parked 22:02,
// drew a second idle alert).
func finishedLeads(home string) (out, parked map[string]bool, unread map[string]string, leads map[string]bool, err error) {
	out, parked, unread, leads = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]bool{}
	var c struct {
		Projects map[string]struct{ Leads map[string]string }
	}
	if _, err := toml.DecodeFile(filepath.Join(home, "projects.toml"), &c); err != nil {
		return out, parked, unread, leads, err
	}
	for p, pc := range c.Projects {
		for role, f := range pc.Leads {
			leads[strings.ToLower(p+":"+role)] = true
			if strings.HasPrefix(f, "git:") {
				continue
			}
			if rest, ok := strings.CutPrefix(f, "~/"); ok {
				h, _ := os.UserHomeDir()
				f = filepath.Join(h, rest)
			}
			g, err := goal.ReadGoal(f)
			var u *goal.Unreadable
			switch {
			case err == nil && strings.HasPrefix(g.Next, "PARKED"):
				out[strings.ToLower(p+":"+role)], parked[strings.ToLower(p+":"+role)] = true, true
			case err == nil && g.Done == 100:
				out[strings.ToLower(p+":"+role)] = true
			case errors.As(err, &u):
				unread[strings.ToLower(p+":"+role)] = u.Error()
			}
		}
	}
	return out, parked, unread, leads, nil
}

// answersDone are the line types that answer a DONE and give no work.
var answersDone = map[string]bool{"VERIFIED": true, "ACK": true, "PASS": true, "LANDED": true}

// handedBack reports whether who, a role under a lead, has handed its work back: its newest line is a DONE and no line
// gives it work after that (Crius 10-30 15:33: appxite-map:uploads and cortex:impact-tester drew an IDLE every 20 min for
// hours after a VERIFIED DONE). A line to it or to its whole team (<project>:all, as Quotes gives work) gives it work,
// but one that answers the DONE: a VERIFIED, ACK, QA PASS or the lead's LANDED. A lead never hands back: its goal says
// when it is finished, and RULES 3.5 wants a lead idle after a DONE sent back to work. The file's order counts, not
// the minute.
func handedBack(home, who string, lead bool) (bool, error) {
	if lead || rank(who) > 0 {
		return false, nil
	}
	lines, _, err := busLines(home, who)
	project := strings.SplitN(who, ":", 2)[0]
	back := false
	for _, m := range lines {
		switch {
		case busName(project, m[3]) == who:
			back = m[2] == "DONE"
		case !answersDone[m[2]] && slices.ContainsFunc(recipients(m[4]), func(r string) bool {
			r = busName(project, r)
			return r == who || r == project+":all"
		}):
			back = false
		}
	}
	return back, err
}

// unwaited gives one alert naming each watched project (every <name>.log on the bus but waits.log) whose bus log no
// live waiter of Crius's has covered for 10 min (Crius 10-30 13:22: a Cortex NEED sat ~20 min unseen with no waiter on
// cortex.log; Falcon missed two lines the same way on 10-29 16:23). Each gap is said once; a project leaves st.Unwaited
// once a waiter covers it again, so a later gap alerts again. A check that cannot look is its own alert, and every gap
// stays as it was. A project whose every lead is parked (finishedLeads) needs no waiter until a line lands in its log
// during the gap that is a NEED or NEED-OWNER, or comes from neither a parked lead of it nor Crius (Crius 10-30 23:19).
// The gap is counted by the log's place, not its stamps (old lines carry none that parse): from its size at the run
// before the gap was seen, as a one-shot waiter exits on a line and the lead may ask the owner next, or from its start
// when that size is not known (review of d848ec9 and 650a615). A log that cannot be read alerts as any gap does.
func unwaited(d Deps, st *state, watch projects) [][2]string {
	logs, err := d.Waiters()
	if err != nil {
		return [][2]string{{"waiters-failed", "the waiter check failed to look: " + err.Error()}}
	}
	_, parked, _, leads, _ := finishedLeads(d.Home) // projects.toml unread: no lead is parked, every gap alerts
	// quiet says whether the gap of a parked team holds nothing for Crius; else why, naming its newest such line ("" when
	// not parked).
	quiet := func(name, log string, from int64) (bool, string) {
		n := 0
		for l := range leads {
			if strings.HasPrefix(l, name+":") {
				if !parked[l] {
					return false, ""
				}
				n++
			}
		}
		b, err := os.ReadFile(log)
		if n == 0 {
			return false, ""
		}
		if err != nil {
			return false, "its bus log could not be read: " + err.Error()
		}
		if from > int64(len(b)) { // cut short since: read it all
			from = 0
		}
		last := "" // the newest line for Crius, the one to name
		for _, line := range strings.Split(string(b[from:]), "\n") {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			if len(f) < 3 {
				last = line
				continue
			}
			who := strings.ToLower(busName(name, f[2]))
			if who != "crius:lead" && (strings.HasPrefix(f[1], "NEED") || !strings.HasPrefix(who, name+":") || !parked[who]) {
				last = line
			}
		}
		if last != "" {
			return false, "its bus has: " + last
		}
		return true, ""
	}
	covered := map[string]bool{}
	for _, l := range logs {
		covered[samePath(l)] = true // crius-wait names the bus by its real path
	}
	buses, _ := filepath.Glob(filepath.Join(d.Home, "bus", "*.log")) // sorted; the pattern is fixed
	gaps, sizes := map[string]waitGap{}, map[string]int64{}
	var due, why []string
	for _, b := range buses {
		name := strings.TrimSuffix(filepath.Base(b), ".log")
		if name == "waits" || !watch.has(name) {
			continue
		}
		if fi, err := os.Stat(b); err == nil { // not known: the next gap reads the whole log
			sizes[name] = fi.Size()
		}
		if covered[samePath(b)] {
			continue
		}
		g, ok := st.Unwaited[name]
		if !ok {
			g.Since, g.From = d.Now, st.BusSizes[name]
		}
		if !g.Said && d.Now.Sub(g.Since) >= waiterAfter {
			if q, w := quiet(name, b, g.From); !q {
				g.Said = true
				due = append(due, name)
				if w != "" {
					why = append(why, name+" has every lead parked, and "+w)
				}
			}
		}
		gaps[name] = g
	}
	st.Unwaited, st.BusSizes = gaps, sizes
	if len(due) == 0 {
		return nil
	}
	text := "no bus waiter covers " + strings.Join(due, ", ") + " for 10+ min: their DONE/NEED lines wake nobody; re-arm the waiter"
	if len(why) > 0 {
		text += " (" + strings.Join(why, "; ") + ")"
	}
	return [][2]string{{"waiter:" + strings.Join(due, ","), text}}
}

// resources gives an alert when free disk is below 20 GB or swap in use above 26 GB, or when they could not be read.
func resources(d Deps, st *state) [][2]string {
	free, swap, err := d.Resources()
	if err != nil {
		return [][2]string{{"resources-failed", "the disk and swap check failed to look: " + err.Error()}}
	}
	var out [][2]string
	// The disk alarm wakes Crius on crossing the line, then only after a further 2 GB drop or 2 h (10-25 morning: the
	// same alarm every few minutes, from the 20 min resend and from disk hovering at the line). Raised only when due,
	// so the alert loop sends it at once and forgets it between.
	if free >= minFreeGB+diskDropGB {
		st.Disk = diskAlarm{}
	}
	if free < minFreeGB && (st.Disk.At.IsZero() || d.Now.Sub(st.Disk.At) >= diskResend ||
		free <= st.Disk.FreeGB-diskDropGB) {
		st.Disk = diskAlarm{At: d.Now, FreeGB: free}
		out = append(out, [2]string{"disk", fmt.Sprintf("disk: %.1f GB free, below %d GB; load the disk-cleanup skill", free, minFreeGB)})
	}
	if swap > maxSwapGB {
		out = append(out, [2]string{"swap", fmt.Sprintf("swap: %.1f GB in use, above %d GB", swap, maxSwapGB)})
	}
	return out
}

// load logs the 1-minute load to logs/load.log, one line a run, for the experiment scorecard (E1, package
// experiments); a load that could not be read or logged is an alert.
func load(d Deps) [][2]string {
	v, err := d.Load()
	if err == nil {
		err = os.MkdirAll(filepath.Join(d.Home, "logs"), 0o700)
	}
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(filepath.Join(d.Home, "logs", "load.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, err = fmt.Fprintf(f, "%s %.2f\n", d.Now.Format(time.RFC3339), v)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err != nil {
		return [][2]string{{"load-failed", "the load check failed to look: " + err.Error()}}
	}
	return nil
}

// tools gives one alert per tool that failed or did not answer.
func tools(d Deps) [][2]string {
	res := d.Tools()
	names := make([]string, 0, len(res))
	for name, err := range res {
		if err != nil && !(name == "cmux" && CmuxClosed(err)) { // cmux closed: the tab check says it (cmuxclosed.go)
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out [][2]string
	for _, name := range names {
		out = append(out, [2]string{"tool:" + name, fmt.Sprintf("tool check: %s does not answer: %v", name, res[name])})
	}
	return out
}

func screenKey(surface, hash string) string { return "screen:" + surface + ":" + hash }
func idleKey(surface, hash string) string   { return "idle:" + surface + ":" + hash }
func handedKey(surface, hash string) string { return "handed:" + surface + ":" + hash }

// Clean makes text safe to type into a Claude prompt as one line: secrets redacted, one line, at most MaxLine runes.
func Clean(s string) string {
	// Redact first: a cut could split a secret so the redactor no longer sees it, and redaction can grow the text.
	// The line is typed: cmux send reads a backslash-n or -r as Enter, so no backslash and no line break reach it.
	text, _ := redact.Redact(s)
	// cmux reads \n as Enter, and control bytes (Ctrl-U, Esc) would edit Crius's prompt: neither may pass.
	text = strings.Join(strings.Fields(strings.Map(printable, text)), " ")
	if r := []rune(text); len(r) > MaxLine {
		text = string(r[:MaxLine]) + "…"
	}
	return text
}

func printable(r rune) rune {
	if r == '\\' {
		return '/'
	}
	if !unicode.IsPrint(r) {
		return ' '
	}
	return r
}

// queuedHint is what Claude shows in an empty input box while messages sent mid-turn wait in its queue.
const queuedHint = "Press up to edit queued messages"

// Prompt gives the text in a Claude Code screen's input box, and whether the screen has one. A box showing only the
// queued-messages hint is empty.
func Prompt(screen string) (string, bool) {
	_, foot, boxed := split(screen)
	if !boxed {
		return "", false
	}
	var lines []string
	for i, line := range strings.Split(foot, "\n") {
		if line = strings.TrimSpace(line); i > 0 && borderRe.MatchString(line) {
			break
		}
		lines = append(lines, line)
	}
	draft := strings.TrimSpace(strings.TrimPrefix(strings.Join(lines, "\n"), "❯"))
	if draft == queuedHint {
		return "", true
	}
	return draft, true
}

// transcriptMarks start a turn's lines at the left edge of a Claude Code screen: a prompt sent, or a reply (⏺, drawn
// as ● on the Linux boxes, ✦ in another output style). Notices drawn there (● high · /effort) are indented.
var transcriptMarks = []string{"❯", "⏺", "●", "✦"}

// Cleared says whether a Claude Code screen shows a session /clear just emptied: it has an input box, and the one line
// above the box that starts a turn is the "❯ /clear" the box sent. /clear wipes the screen, so its text shows there
// once, however often the command menu showed it before; an old turn left on screen means it did not land.
func Cleared(screen string) bool {
	body, _, boxed := split(screen)
	if !boxed {
		return false
	}
	var turns []string
	for _, line := range strings.Split(body, "\n") {
		for _, mark := range transcriptMarks {
			if strings.HasPrefix(line, mark) {
				turns = append(turns, strings.TrimSpace(strings.TrimPrefix(line, mark)))
			}
		}
	}
	return len(turns) == 1 && turns[0] == "/clear"
}

// split cuts a Claude Code screen at its input box: what is above it, what is below it, and whether it has one.
func split(text string) (body, foot string, boxed bool) {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 2; i >= 0; i-- {
		if borderRe.MatchString(strings.TrimSpace(lines[i])) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "❯") {
			return strings.Join(lines[:i], "\n"), strings.Join(lines[i+1:], "\n"), true
		}
	}
	return text, "", false
}

// session gives the bus name ("quotes:lead") and role of a tab, from the input box border or else the tab title.
func session(text, title string) (who, role string) {
	name := title
	lines := strings.Split(text, "\n")
	for i := len(lines) - 2; i >= 0; i-- {
		if m := borderRe.FindStringSubmatch(strings.TrimSpace(lines[i])); m != nil && m[1] != "" &&
			strings.HasPrefix(strings.TrimSpace(lines[i+1]), "❯") {
			name = m[1]
			break
		}
	}
	m := sessionRe.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return "", ""
	}
	return m[1] + ":" + m[2], m[2]
}

// restartReady gives the restart word (store.RestartWord) the last reply above the input box holds, or "". A screen
// with no reply marker has no last reply to read.
func restartReady(body string) string {
	lines := strings.Split(body, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "⏺") {
			return store.RestartWord(strings.Join(lines[i:], "\n"))
		}
	}
	return ""
}

// lastFrom gives the time of the newest whole line sent by who ("quotes:lead") on its project's bus, of type typ or
// any type for "". found is false when the project has no bus.
func lastFrom(home, who, typ string, now time.Time) (last time.Time, found bool, err error) {
	lines, found, err := busLines(home, who)
	for _, m := range lines {
		if m[3] != who || typ != "" && m[2] != typ {
			continue
		}
		if at, err := lineTime(m[1], now); err == nil && at.After(last) {
			last = at
		}
	}
	return last, found, err
}

// parkedOnBus reports whether who's newest line on its project's bus, sent by it or to it by name, parks it (Crius
// 10-23 00:26; ORDER 10-22 01:49: cortex:lead, parked by an ORDER, drew idle wakes): a PARKED or PAUSE line, or one
// with a sentence that is a park ("Park now, waiter armed.", "Stay parked: no demo item", "parked (quota): …"). A park
// goes down, from crius:lead to a project's lead to its other roles, or up from the role it parks ("Parked until QA"
// to its lead): the lead that parks a worker is not parked by it. A sentence that only mentions parking ("then park"
// after work, "P2 is parked", "park it in refs/wip") does not count: a role told to work first still wakes when idle.
// Lines to <project>:all neither park nor unpark: a whole project is ~/.crius/parked. unparked is the minute of the
// line that ended the newest park, where an idle spell starts afresh (review: a park and an unpark between two runs).
func parkedOnBus(home, who string, now time.Time) (parked bool, unparked time.Time, err error) {
	lines, _, err := busLines(home, who)
	project := strings.SplitN(who, ":", 2)[0]
	for _, m := range lines {
		if m[3] == "crius:wakewatch" { // a machine alert gives no work: it neither parks nor un-parks (review P3-1)
			continue
		}
		from, to := busName(project, m[3]), recipients(m[4])
		for i, r := range to {
			to[i] = busName(project, r)
		}
		aimed := false // a park on this line would park who
		switch {
		case from == who: // sent up: every recipient is above who ("thanks. Park now." to P5 cc Crius parks P5 alone)
			aimed = len(to) > 0 && !slices.ContainsFunc(to, func(r string) bool { return rank(r) <= rank(who) })
		case slices.Contains(to, who):
			aimed = rank(from) > rank(who)
		default:
			continue
		}
		parks := m[2] == "PARKED" || m[2] == "PAUSE" || m[2] == "PAUSED"
		for _, s := range sentenceRe.Split(m[5], -1) {
			s = strings.TrimSpace(s)
			if l := labelRe.FindStringSubmatch(s); l != nil && slices.Contains(to, busName(project, l[1])) {
				if busName(project, l[1]) != who {
					continue // "P4: parked; P5: fix item 4." parks P4 alone
				}
				s = s[len(l[0]):]
			}
			parks = parks || parkRe.MatchString(s)
		}
		if parked && !(aimed && parks) {
			if at, err := lineTime(m[1], now); err == nil {
				unparked = at
			}
		}
		parked = aimed && parks
	}
	return parked, unparked, err
}

var (
	sentenceRe = regexp.MustCompile(`[.!?;](?:\s+|$)`)
	labelRe    = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*):\s+`)
	parkRe     = regexp.MustCompile(`(?i)^(?:stay\s+)?park(?:ed)?(?:\s+(?:for\s+)?now)?(?:$|\s*[,(:]|\s+(?:until|pending)\b)`)
)

// busName gives the full bus name of a role on project's bus: Quotes builders post as "P5" (quotes:p5), and "crius"
// is crius:lead.
func busName(project, name string) string {
	switch {
	case strings.Contains(name, ":"):
		return name
	case strings.EqualFold(name, "crius"):
		return "crius:lead"
	}
	return project + ":" + strings.ToLower(name)
}

// rank orders who may park whom: crius:lead over a project's lead over its other roles.
func rank(who string) int {
	switch {
	case who == "crius:lead":
		return 2
	case strings.HasSuffix(who, ":lead"):
		return 1
	}
	return 0
}

// busLines gives the parsed whole lines of the bus log of who's project, each with its text after the header as its
// last field. found is false when that log does not exist yet.
func busLines(home, who string) (lines [][]string, found bool, err error) {
	b, err := os.ReadFile(filepath.Join(home, "bus", strings.SplitN(who, ":", 2)[0]+".log"))
	if os.IsNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return parseBusLines(b), true, nil
}

// parseBusLines gives the parsed whole lines of a bus log's text, each with its text after the header as its last field.
func parseBusLines(b []byte) (lines [][]string) {
	for _, line := range strings.Split(string(b[:bytes.LastIndexByte(b, '\n')+1]), "\n") {
		if m := lineRe.FindStringSubmatch(line); m != nil {
			lines = append(lines, append(m, line[len(m[0]):]))
		}
	}
	return lines
}

// asks reports whether a screen waits on someone: its newest status emoji is ❓, or a dialog offers numbered options.
func asks(text string) bool {
	return dialogRe.MatchString(text) || asksOwner(text)
}

// asksOwner reports whether a screen's newest status emoji is ❓: the last reply asks the owner something.
func asksOwner(text string) bool {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if j := strings.LastIndexAny(lines[i], "❓✅⏳"); j >= 0 {
			return strings.HasPrefix(lines[i][j:], "❓")
		}
	}
	return false
}

// unnamed alerts on each workspace with a default name or no colour, and on each team tab (its input box names a
// session) whose name does not start with its project: the owner found such tabs three times before (ORDER 10-22
// 13:36). It looks at every workspace, watched project or not.
func unnamed(d Deps, screens []Screen) [][2]string {
	var alerts [][2]string
	wss, err := d.Workspaces()
	if err != nil && !CmuxClosed(err) { // cmux closed: the tab check says it (cmuxclosed.go)
		alerts = append(alerts, [2]string{"looks-failed", "the workspace name and colour check failed to look: " + err.Error()})
	}
	for _, w := range wss {
		var miss []string
		if !w.Named {
			miss = append(miss, "no name")
		}
		if w.Color == "" {
			miss = append(miss, "no colour")
		}
		if miss != nil {
			alerts = append(alerts, [2]string{"look:" + w.Ref, fmt.Sprintf("workspace %s %q has %s: crius-spawn names and colours a "+
				"project's workspace, or set it with cmux workspace-action", w.Ref, w.Title, strings.Join(miss, " and "))})
		}
	}
	for _, s := range screens {
		who, role := session(s.Text, s.Title)
		if project, _, _ := strings.Cut(who, ":"); who != "" && !strings.HasPrefix(strings.ToLower(s.Title), strings.ToLower(project)) {
			alerts = append(alerts, [2]string{"tabname:" + s.Surface, fmt.Sprintf("tab %s %q runs %s but is not named for it: "+
				"cmux rename-tab --surface %s -- '%s · %s'", s.Surface, s.Title, who, s.Surface, project, role)})
		}
	}
	return alerts
}

// hooks is what crius-hook's state files say on this run, and the log lines where they and the screen disagree.
type hooks struct {
	decide  bool                          // ~/.crius/wakewatch-mode says "decide": the state decides, not the screen
	surface map[string]sessionstate.State // cmux surface id -> the state that speaks for that tab
	session map[string]sessionstate.State // session id -> its live state
	prev    map[string][2]string
	views   map[string][2]string
	log     []string
	now     time.Time
	blind   bool            // this run could not read the sessions, the states or the screens: what it did not see stays as last seen
	kept    map[string]bool // pairs this run could not look at (keep): a later pick leaves them as last seen
}

// readHooks reads the mode file and the state of each live session: one Claude Code lists as running (ss) and the
// hook has not marked ended. With no session list nothing says which states are live, so the screen decides alone.
// A missing state folder is loud only in decide mode: before the hook is installed it is expected.
func readHooks(d Deps, prev map[string][2]string, ss []Session, sesErr error) (*hooks, [][2]string) {
	h := &hooks{surface: map[string]sessionstate.State{}, session: map[string]sessionstate.State{}, prev: prev,
		views: map[string][2]string{}, kept: map[string]bool{}, now: d.Now}
	var out [][2]string
	p := filepath.Join(d.Home, "wakewatch-mode")
	if b, err := os.ReadFile(p); err != nil && !os.IsNotExist(err) {
		out = append(out, [2]string{"mode-failed", fmt.Sprintf("%s could not be read, so the screen decides: %v", p, err)})
	} else if m := strings.TrimSpace(string(b)); m == "decide" {
		h.decide = true
	} else if m != "observe" && m != "" {
		out = append(out, [2]string{"mode-failed", fmt.Sprintf("%s says %q, not observe or decide, so the screen decides", p, m)})
	}
	states, err := d.States()
	if err != nil && (h.decide || !errors.Is(err, fs.ErrNotExist)) {
		out = append(out, [2]string{"states-failed", "crius-hook's session states could not be read: " + err.Error()})
	}
	h.blind = err != nil || sesErr != nil
	if sesErr != nil {
		return h, append(out, [2]string{"sessions-failed", "the session list could not be read, so the screen decides alone: " + sesErr.Error()})
	}
	live := map[string]bool{}
	for _, s := range ss {
		live[s.ID] = true
	}
	for _, s := range states {
		if !live[s.SessionID] || s.State != sessionstate.Running && s.State != sessionstate.Waiting && s.State != sessionstate.Idle {
			continue
		}
		h.session[s.SessionID] = s
		// A child claude run inside a tab (codex-ask's) shares its surface id. A waiting session speaks for the tab, so
		// a child's newer "running" never hides the parent's dialog; otherwise the newest state does.
		o, ok := h.surface[s.Surface]
		waits, owaits := s.State == sessionstate.Waiting, o.State == sessionstate.Waiting
		if s.Surface != "" && (!ok || waits && !owaits || waits == owaits && s.Time.After(o.Time)) {
			h.surface[s.Surface] = s
		}
	}
	return h, out
}

// wrongFolder names each live session that is its role's current one but runs in another Claude Code config folder
// than its role's start filed (crius-hook keeps that one on a restart and a /clear): another account or persona (Crius
// 10-29 00:28, cmux restored sessions with no CLAUDE_CONFIG_DIR). crius-spawn -resume brings it back in the filed
// folder. Typed once, like a bus line: a resume that aitch's route sends elsewhere again must not wake Crius for ever.
// The same goes before a restart for the folder its cmux tab would restore it in, or none, where Claude begins on
// ~/.claude (crius:lead 10-29 05:56: alert only, cmux's records are its own). A folder of another Max account of the
// same persona is the role's own seat (quota.SameSeat; crius:lead 11-07 19:58); with accounts.toml unread, it is not,
// and that is said. A tab cmux has no record of (ErrTabGone: closed) is dropped from the check with one INFO line in the
// state log, said again only after a run that did not find it gone (crius:lead 11-10: a tab closed on purpose alerted three times).
func wrongFolder(d Deps, st *state, h *hooks) [][2]string {
	var out [][2]string
	gone := map[string]bool{}
	if h.blind { // a run that could not see every session keeps the tabs known as gone, or the next run says them again
		maps.Copy(gone, st.TabsGone)
	}
	defer func() { st.TabsGone = gone }()
	var unread error
	var as *quota.Accounts
	var asErr error
	read := false
	same := func(a, b string) bool {
		if samePath(a) == samePath(b) {
			return true
		}
		if !read {
			as, asErr = quota.LoadAccounts(d.Home)
			read = true
		}
		return asErr == nil && as.SameSeat(a, b)
	}
	for _, id := range slices.Sorted(maps.Keys(h.session)) {
		s := h.session[id]
		if s.Project == "" || s.Role == "" || s.Config == "" {
			continue
		}
		r, err := sessionstate.ReadRole(filepath.Join(d.Home, "roles"), s.Project, s.Role)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			out = append(out, [2]string{"role-unread:" + id, "the folder check could not read its role file: " + err.Error()})
		}
		if err != nil || r.SessionID != id || r.FiledConfig() == "" {
			continue
		}
		if !same(r.FiledConfig(), s.Config) {
			out = append(out, [2]string{"folder:" + id + ":" + s.Config, fmt.Sprintf(
				"%s · %s (session %s) runs in %s, but its role started in %s: another account or persona. Stop its Claude, then crius-spawn -resume %s %s",
				s.Project, s.Role, id, s.Config, r.FiledConfig(), s.Project, s.Role)})
		}
		if s.Surface == "" { // not in a cmux tab: nothing restores it
			continue
		}
		cs, err := d.Restore(s.Surface)
		if errors.Is(err, ErrTabGone) {
			gone[s.Surface] = true
			if !st.TabsGone[s.Surface] {
				h.log = append(h.log, fmt.Sprintf("%s INFO restore-gone:%s %s · %s (session %s): cmux has no tab %s, so it keeps no restore record; dropped from the restore check: %v",
					h.now.Format(time.RFC3339), s.Surface, s.Project, s.Role, id, s.Surface, err))
			}
			continue
		}
		if CmuxClosed(err) { // cmux closed keeps no record to read: a state, said once by CmuxGone (cmuxclosed.go)
			continue
		}
		if err != nil {
			unread = cmp.Or(unread, err)
			continue
		}
		// a record with no folder restores where Claude begins with none, ~/.claude: right for a role filed there (Crius 22:43)
		def := ""
		if u, err := os.UserHomeDir(); err == nil {
			def = filepath.Join(u, ".claude")
		}
		i := slices.IndexFunc(cs, func(c string) bool {
			if c == "" {
				c = def
			}
			return c == "" || !same(c, r.FiledConfig())
		})
		if i < 0 {
			continue
		}
		c := cs[i]
		where := c
		if c == "" {
			where = "~/.claude (its record names no folder)"
		}
		out = append(out, [2]string{"restore:" + id + ":" + c, fmt.Sprintf(
			"%s · %s (session %s, tab %s %s): a cmux restart would bring it back in %s, but its role started in %s. Stop its Claude, then crius-spawn -resume %s %s",
			s.Project, s.Role, id, s.Workspace, s.Surface, where, r.FiledConfig(), s.Project, s.Role)})
	}
	if unread != nil {
		out = append(out, [2]string{"restore-unread", "the restore check could not read a cmux tab's restore record: " + unread.Error()})
	}
	if asErr != nil {
		out = append(out, [2]string{"accounts-unread", "the folder check could not read accounts.toml, so a move between Max accounts reads as another account: " + asErr.Error()})
	}
	return out
}

// samePath is p with links resolved, so two spellings of one folder compare equal; p cleaned when it cannot be resolved.
func samePath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// pick gives the view that decides, the screen's or the state's, and logs the pair when it changed since the last run
// and either pair disagrees: one line when they start to disagree, one when they agree again. A run blind to the
// screens, sessions or states logs nothing and keeps the last pair: what it judged from may be missing (OF6). So does a
// pair this run kept, its tab unread.
func (h *hooks) pick(key, what, screen, state string) string {
	v, p := [2]string{screen, state}, h.prev[key]
	if h.blind || h.kept[key] {
		h.keep(key)
	} else {
		h.views[key] = v
	}
	if !h.blind && !h.kept[key] && v != p && (screen != state || p[0] != p[1]) {
		decides := "screen"
		if h.decide {
			decides = "state"
		}
		h.log = append(h.log, fmt.Sprintf("%s %s %q screen=%s state=%s decides=%s", h.now.Format(time.RFC3339), key, what,
			screen, state, decides))
	}
	if h.decide {
		return state
	}
	return screen
}

// keep carries a pair this run could not look at (its tab or bus unread) as last seen, so the next run that sees it
// does not log it again as new (OF6).
func (h *hooks) keep(key string) {
	h.kept[key] = true
	if v, ok := h.prev[key]; ok {
		h.views[key] = v
	}
}

// finish closes the pairs of the last run that this run did not see: kept as they were when it was blind, and a
// disagreement that went (its tab gone, busy or parked) gets one "gone" line, so statelog does not judge it open.
func (h *hooks) finish() {
	for _, key := range slices.Sorted(maps.Keys(h.prev)) {
		p := h.prev[key]
		if _, ok := h.views[key]; ok {
			continue
		}
		if h.blind {
			h.views[key] = p
		} else if p[0] != p[1] {
			h.pick(key, "", "gone", "gone")
			delete(h.views, key)
		}
	}
}

// spinRe is Claude Code's working line above the input box: a mark, a verb ending in "…", then the time it has worked
// or "esc to interrupt" in brackets ("✽ Garnishing… (3m 14s · ↓ 3.4k tokens)" in 2.1.308). Its words quoted in a
// tool's output are not one (review 10-22). A verb can hold any mark but "(": "Razzle-dazzling", "Beboppin'".
var spinRe = regexp.MustCompile(`^\s*[^\s\w]\s+\w[^(]*…\s*\((?:\d+[hms]\b[^)]*|[^)]*esc to interrupt[^)]*)\)\s*$`)

// spinning says whether the working line is in the last 15 lines above the input box (a todo list can sit between).
func spinning(text string) bool {
	body, _, boxed := split(text)
	if !boxed {
		return false
	}
	lines := strings.Split(body, "\n")
	for _, l := range lines[max(0, len(lines)-15):] {
		if spinRe.MatchString(l) {
			return true
		}
	}
	return false
}

// background says whether a screen reads as busy only for its background jobs (shells, monitors, agents): it has its
// input box, and no working line.
func background(text string) bool {
	_, foot, boxed := split(text)
	return boxed && jobsRe.MatchString(foot) && !spinning(text) && !strings.Contains(text, "esc to interrupt")
}

// screenView is what a tab's screen says: "asks" (a dialog or a question), "busy" (working, jobs running, or no input
// box to read) or "idle".
func screenView(text string) string {
	_, foot, boxed := split(text)
	switch {
	case asks(text):
		return "asks"
	case !boxed || strings.Contains(text, "esc to interrupt") || jobsRe.MatchString(foot):
		return "busy"
	}
	return "idle"
}

// stateView is what a session's crius-hook state says, in screenView's words. The screen still adds what no hook
// tells: a tool approved in its dialog runs (the working line) while the state still says waiting, a turn that ended
// on a question (❓), and background jobs that run after the turn. "running" with no working line on screen is a
// state the hook missed the end of (an API error, a dialog no hook sees): the screen decides.
func stateView(s sessionstate.State, text string) string {
	_, foot, _ := split(text)
	switch {
	case s.State == sessionstate.Running && spinning(text):
		return "busy"
	case s.State == sessionstate.Running:
		return screenView(text)
	case s.State == sessionstate.Waiting && spinning(text):
		return "busy"
	case s.State == sessionstate.Waiting:
		return "asks"
	case jobsRe.MatchString(foot):
		return "busy"
	case asksOwner(text):
		return "asks"
	}
	return "idle"
}

// hookLog gives one alert each time crius-hook.log grows, with its last line: the hook exits 0 on its own errors so
// it never blocks a session, and this log is the only place they show.
func hookLog(home string, st *state) [][2]string {
	p := filepath.Join(home, "logs", "crius-hook.log")
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		st.HookLog = 0
		return nil
	} else if err != nil {
		return [][2]string{{"hooklog-failed", "crius-hook's error log could not be read: " + err.Error()}}
	}
	if fi.Size() < st.HookLog { // cut or replaced: all of it is new
		st.HookLog = 0
	}
	if fi.Size() == st.HookLog {
		return nil
	}
	n, last, err := countLines(p, st.HookLog, fi.Size())
	if err != nil {
		return [][2]string{{"hooklog-failed", "crius-hook's error log could not be read: " + err.Error()}}
	}
	st.HookLog = fi.Size()
	return [][2]string{{fmt.Sprintf("hooklog:%d", fi.Size()), fmt.Sprintf("crius-hook logged %d new error line(s) in %s; "+
		"the last: %s", n, p, last)}}
}

// countLines counts the lines of the file at p from byte from to byte to and gives the last one, reading 64 KB at a
// time: the first run after a start sees all of a log that may be big (OF6).
func countLines(p string, from, to int64) (n int, last string, err error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	var end byte
	for at := from; at < to; {
		k, err := f.ReadAt(buf[:min(int64(len(buf)), to-at)], at)
		if err != nil {
			return 0, "", err
		}
		n += bytes.Count(buf[:k], []byte("\n"))
		end = buf[k-1]
		at += int64(k)
	}
	if end != '\n' {
		n++
	}
	// The last line starts after the last "\n" before its own end: look back for it, then give up to 64 KB from there.
	stop, start := to, from
	if end == '\n' {
		stop--
	}
	for at := stop; at > from; {
		k := min(int64(len(buf)), at-from)
		if _, err := f.ReadAt(buf[:k], at-k); err != nil {
			return 0, "", err
		}
		if i := bytes.LastIndexByte(buf[:k], '\n'); i >= 0 {
			start = at - k + int64(i) + 1
			break
		}
		at -= k
	}
	line := buf[:min(int64(len(buf)), stop-start)]
	if _, err := f.ReadAt(line, start); err != nil {
		return 0, "", err
	}
	return n, string(line), nil
}

// stateLogMax is the size at which a state log is moved to <name>.1 and started afresh.
const stateLogMax = 1 << 20

// appendLines adds lines to the file at p, making its folder. A file past stateLogMax first moves to p.1, replacing
// the one there.
func appendLines(p string, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if fi, err := os.Stat(p); err == nil && fi.Size() >= stateLogMax {
		if err := os.Rename(p, p+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strings.Join(lines, "\n") + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
