package wakewatch

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/orzazade/crius/internal/goal"
	"github.com/orzazade/crius/internal/store"
)

// stallAfter is how long a bet's lead may go with no bus line of its own and no commit in its project's repos while its
// GOAL has open milestones (Crius lead 12-10 18:01: a bet lead stalled silently three times in one week, 12-07..12-09
// and twice on 12-10, while every other check looked at a live session, a tab or a line to Crius).
const stallAfter = 2 * time.Hour

// remindAfter is how long a stall alarm stands before it is said again while the stall lasts: one alarm typed into
// Crius's tab scrolls away (synapse:lead sat 32 h after one alarm, 12-11 06:18 .. 12-12 12:17).
const remindAfter = 6 * time.Hour

// BetsFile is the list of the bet projects: one project (its bus name) per line, # starts a comment. Paths after the
// name are more repos whose commits count for it, beside the repos= of its projects.toml entry ("~/" is the home
// folder). "@box" (a machine of Remotes) says the bet's live bus is on that box: its GOAL, bus and the repos named are
// then read there, and its repos= are not counted (they are Mac paths). A missing file is said; a file that names no
// project watches none.
func BetsFile(home string) string { return filepath.Join(home, "state", "bets.projects") }

type bet struct {
	project string
	host    string // the box of Remotes that holds its live bus ("@legion" in the list); "" on the Mac
	repos   []string
}

// readBets reads BetsFile.
func readBets(home string) ([]bet, error) {
	b, err := os.ReadFile(BetsFile(home))
	if err != nil {
		return nil, err
	}
	var out []bet
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.FieldsFunc(line, unicode.IsSpace)
		if len(f) == 0 {
			continue
		}
		bt := bet{project: strings.ToLower(f[0])}
		for _, r := range f[1:] {
			if h, ok := strings.CutPrefix(r, "@"); ok {
				if bt.host != "" {
					return nil, fmt.Errorf("bet %s names two boxes (@%s, @%s)", bt.project, bt.host, h)
				}
				bt.host = strings.ToLower(h)
			} else {
				bt.repos = append(bt.repos, r)
			}
		}
		if bt.host == "" { // on a box, a repo's "~/" is the box's home: it stays as written
			for i, r := range bt.repos {
				bt.repos[i] = expandHome(r)
			}
		}
		out = append(out, bt)
	}
	return out, nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, rest)
	}
	return p
}

// BetRead is what the bet check asks a box for, about one bet whose live bus is there. Paths are as on the box: "~/" is
// its home folder.
type BetRead struct {
	Goals   []string  // the GOAL files of the bet's leads
	Bus     string    // the bet's live bus log
	Senders []string  // the names (lower case) whose bus lines are wanted: each lead's full bus name and its short one
	Repos   []string  // repos whose newest commit counts
	Until   time.Time // commits after it are not counted
}

// BetFound is what a box gave for a BetRead. Any part it could not read is the call's error instead.
type BetFound struct {
	Goals  map[string]string // GOAL path (as asked) -> its text
	Bus    []byte            // the newest bus lines of the senders asked for, whole lines, oldest first
	Commit time.Time         // the newest commit in the repos at or before Until; zero when none
}

// betLook is one look at every bet: the alerts, and one row per bet lead saying what was found (BetsDry).
type betLook struct {
	alerts [][2]string
	rows   []string
}

// betStalls gives one alert per stall of a bet's lead (each leads= role of a project in BetsFile): its GOAL block has
// a milestone not done ([ ] or [~]), and it has posted no line on its project's bus and no commit landed in the
// project's repos for stallAfter. Whether its session lives, idles, waits or was settled does not count: those are what
// hid the 12-07..12-10 stalls. Run types a "stall:<role>" key and keeps it while the stall lasts, saying it again each
// remindAfter; a line or commit of the role dated after that alarm (typed, Run's st.Typed) makes the next stall a new one. The key holds no stall start:
// a newest commit that goes (a deleted branch) would move the start back and alarm again for the same stall. A lead
// parked in ~/.crius/parked or by its GOAL ("Next: PARKED …") is not watched. A list, projects.toml, bus, GOAL block or
// repo that cannot be read is an alert of its own (bet-unread:<project> keeps that project's stall keys), and that
// project's leads get no verdict.
func betStalls(d Deps, typed map[string]time.Time, park parked) betLook {
	var lk betLook
	unread := func(key, what string) {
		lk.alerts = append(lk.alerts, [2]string{key, "the bet stall check cannot read " + what})
		lk.rows = append(lk.rows, "UNREAD "+what)
	}
	bets, err := readBets(d.Home)
	if err != nil {
		unread("bets-failed", "the bet list, so no bet is watched for a stall: "+err.Error())
		return lk
	}
	if len(bets) == 0 {
		return lk
	}
	var c struct {
		Projects map[string]struct {
			Leads map[string]string
			Repos []string
		}
	}
	if _, err := toml.DecodeFile(filepath.Join(d.Home, "projects.toml"), &c); err != nil {
		unread("bets-failed", "projects.toml, so no bet is watched for a stall: "+err.Error())
		return lk
	}
	for _, bt := range bets {
		p := bt.project
		key := "bet-unread:" + p
		pc, ok := c.Projects[p]
		if !ok || len(pc.Leads) == 0 {
			unread(key, "bet "+p+" of "+BetsFile(d.Home)+": it is not in projects.toml or names no leads=, so its GOAL is not known")
			continue
		}
		if park[p] {
			lk.rows = append(lk.rows, p+": parked")
			continue
		}
		var lines [][]string
		var commit time.Time
		var readGoal func(f string) (*goal.Goal, error)
		if bt.host != "" {
			var err error
			if lines, commit, readGoal, err = betOnBox(d, bt, pc.Leads); err != nil {
				unread(key, "bet "+p+" on its box "+bt.host+": "+err.Error())
				continue
			}
		} else {
			// A bus whose live log is on another machine: the Mac's log is a stale copy (store.RemoteCopy). Its old lines
			// would be a false stall: the list must name the box ("@legion") so it is read there.
			log := filepath.Join(d.Home, "bus", p+".log")
			use, remote, err := store.RemoteCopy(log)
			if err != nil {
				unread(key, "the remote-copy marker of bet "+p+" ("+log+".remote): "+err.Error())
				continue
			}
			if remote {
				unread(key, "bet "+p+": its live bus is on another box ("+p+".log.remote: "+use+"), so this Mac cannot judge it; name the box in "+BetsFile(d.Home)+" (\"@legion\")")
				continue
			}
			var found bool
			lines, found, err = busLines(d.Home, p+":")
			if err == nil && !found {
				err = os.ErrNotExist
			}
			if err == nil {
				// A lead posts to whoever it answers (crius-next:build -> crius:lead lands in crius.log): its line on any
				// bus log is its own line (12-12: flagged stalled while it posted on crius.log at 09:01 and 12:11).
				var more [][]string
				more, err = otherBusLines(d.Home, p+".log")
				lines = append(lines, more...)
			}
			if err != nil {
				unread(key, "the bus of bet "+p+" ("+log+"): "+err.Error())
				continue
			}
			var bad []string
			for _, r := range slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(pc.Repos), bt.repos...)))) {
				at, err := d.LastCommit(expandHome(r), d.Now)
				if err != nil {
					bad = append(bad, r+": "+err.Error())
				} else if at.After(commit) {
					commit = at
				}
			}
			if len(bad) > 0 {
				unread(key, "the repo of bet "+p+", so a commit there is not known: "+strings.Join(bad, "; "))
				continue
			}
			readGoal = func(f string) (*goal.Goal, error) { return goal.ReadGoal(expandHome(f)) }
		}
		for _, role := range slices.Sorted(maps.Keys(pc.Leads)) {
			who := strings.ToLower(p + ":" + role)
			if park.has(who, p) {
				lk.rows = append(lk.rows, who+": parked")
				continue
			}
			f := pc.Leads[role]
			if strings.HasPrefix(f, "git:") {
				unread(key, "the GOAL of "+who+": its status file is a git object ("+f+"), which wakewatch does not read")
				continue
			}
			g, err := readGoal(f)
			if err != nil {
				unread(key, "the GOAL of "+who+" ("+f+"): "+err.Error())
				continue
			}
			open := 0
			for _, m := range g.Milestones {
				if m.State != goal.Done {
					open++
				}
			}
			switch {
			case strings.HasPrefix(g.Next, "PARKED"):
				lk.rows = append(lk.rows, who+": GOAL parked")
				continue
			case open == 0:
				lk.rows = append(lk.rows, who+": GOAL has no open milestone")
				continue
			}
			var lastAt time.Time
			last := ""
			for _, m := range lines {
				at, err := lineTime(m[1], d.Now)
				if err != nil || at.After(d.Now) || busName(p, strings.ToLower(m[3])) != who {
					continue
				}
				if !at.Before(lastAt) {
					lastAt, last = at, m[0]+m[5]
				}
			}
			since := lastAt
			if commit.After(since) {
				since = commit
			}
			quiet := d.Now.Sub(since)
			if quiet < stallAfter {
				lk.rows = append(lk.rows, fmt.Sprintf("%s: active %s ago, %d open milestone(s)", who, quietFor(quiet), open))
				continue
			}
			if last == "" {
				last = "none on the bus"
			} else if r := []rune(last); len(r) > 300 {
				last = string(r[:300]) + "…"
			}
			ago := "ever"
			if !since.IsZero() {
				ago = "for " + quietFor(quiet)
			}
			sk := "stall:" + who
			if at, ok := typed[sk]; ok && (since.After(at) || d.Now.Sub(at) >= remindAfter) { // a new stall, or one said 6 h ago
				delete(typed, sk)
			}
			text := fmt.Sprintf("bet %s stalled: no bus line from it and no commit in %s's repos %s, with %d open GOAL milestone(s); its last line: %s",
				who, p, ago, open, last)
			lk.alerts = append(lk.alerts, [2]string{sk, text})
			lk.rows = append(lk.rows, "STALLED "+text)
		}
	}
	return lk
}

// BetsDry looks at every bet now as the 5-min run does and gives one row per bet lead and the alerts it would raise;
// it sends nothing and keeps no state.
func BetsDry(d Deps) []string {
	park, pa := readParked(d.Home)
	lk := betStalls(d, nil, park)
	out := lk.rows
	for _, a := range pa {
		out = append(out, "UNREAD "+a[1])
	}
	if len(out) == 0 {
		out = append(out, "no bet in "+BetsFile(d.Home))
	}
	return out
}

// quietFor says a silence in hours and minutes, or days and hours past two days.
func quietFor(d time.Duration) string {
	if d >= 48*time.Hour {
		h := int(d / time.Hour)
		return fmt.Sprintf("%d d %d h", h/24, h%24)
	}
	m := int(d / time.Minute)
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// betOnBox reads a bet whose live bus is on a box of Remotes, in one BetRemote call: its leads' own lines on that bus,
// the newest commit in the repos the list names (paths on the box), and a reader of its leads' GOAL files as they are
// there. A GOAL path of projects.toml under the Mac's home folder is taken as the same path under the box's home (each
// box keeps ~/.crius like the Mac).
func betOnBox(d Deps, bt bet, leads map[string]string) ([][]string, time.Time, func(string) (*goal.Goal, error), error) {
	if _, ok := Remotes[bt.host]; !ok {
		return nil, time.Time{}, nil, fmt.Errorf("%q is no box the watch knows (%s)", bt.host, strings.Join(slices.Sorted(maps.Keys(Remotes)), ", "))
	}
	macHome, _ := os.UserHomeDir()
	onBox := func(f string) (string, error) {
		if strings.HasPrefix(f, "~/") {
			return f, nil
		}
		if rest, ok := strings.CutPrefix(f, macHome+"/"); ok && macHome != "" {
			return "~/" + rest, nil
		}
		return "", fmt.Errorf("the GOAL file %s is not under the home folder, so where it is on the box is not known", f)
	}
	r := BetRead{Bus: "~/.crius/bus/" + bt.project + ".log", Repos: bt.repos, Until: d.Now}
	for _, role := range slices.Sorted(maps.Keys(leads)) {
		f := leads[role]
		if strings.HasPrefix(f, "git:") {
			continue // said per lead by the caller
		}
		g, err := onBox(f)
		if err != nil {
			return nil, time.Time{}, nil, err
		}
		r.Goals = append(r.Goals, g)
		role = strings.ToLower(role)
		r.Senders = append(r.Senders, bt.project+":"+role)
		if !strings.Contains(role, ":") {
			r.Senders = append(r.Senders, role)
		}
	}
	r.Goals = slices.Compact(slices.Sorted(slices.Values(r.Goals)))
	r.Senders = slices.Compact(r.Senders)
	got, err := d.BetRemote(bt.host, r)
	if err != nil {
		return nil, time.Time{}, nil, err
	}
	readGoal := func(f string) (*goal.Goal, error) {
		g, err := onBox(f)
		if err != nil {
			return nil, err
		}
		text, ok := got.Goals[g]
		if !ok {
			return nil, fmt.Errorf("the box gave no text for %s", g)
		}
		return goal.ParseGoal(text)
	}
	return parseBusLines(got.Bus), got.Commit, readGoal, nil
}

// otherBusLines gives the parsed lines of every bus log in home/bus except skip (the caller read it already).
func otherBusLines(home, skip string) ([][]string, error) {
	logs, err := filepath.Glob(filepath.Join(home, "bus", "*.log"))
	if err != nil {
		return nil, err
	}
	var lines [][]string
	for _, l := range logs {
		if filepath.Base(l) == skip {
			continue
		}
		b, err := os.ReadFile(l)
		if err != nil {
			return nil, err
		}
		lines = append(lines, parseBusLines(b)...)
	}
	return lines, nil
}
