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

// BetsFile is the list of the bet projects: one project (its bus name) per line, # starts a comment. Paths after the
// name are more repos whose commits count for it, beside the repos= of its projects.toml entry ("~/" is the home
// folder). A missing file is said; a file that names no project watches none.
func BetsFile(home string) string { return filepath.Join(home, "state", "bets.projects") }

type bet struct {
	project string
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
			bt.repos = append(bt.repos, expandHome(r))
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

// betLook is one look at every bet: the alerts, and one row per bet lead saying what was found (BetsDry).
type betLook struct {
	alerts [][2]string
	rows   []string
}

// betStalls gives one alert per stall of a bet's lead (each leads= role of a project in BetsFile): its GOAL block has
// a milestone not done ([ ] or [~]), and it has posted no line on its project's bus and no commit landed in the
// project's repos for stallAfter. Whether its session lives, idles, waits or was settled does not count: those are what
// hid the 12-07..12-10 stalls. Run types a "stall:<role>" key once and keeps it while the stall lasts; a line or commit
// of the role dated after that alarm (typed, Run's st.Typed) makes the next stall a new one. The key holds no stall start:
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
		// A bus whose live log is on another machine: the Mac's log is a stale copy (store.RemoteCopy), and no cheap read of
		// the live one exists (the wrappers its marker names only post, over ssh). Its old lines would be a false stall.
		log := filepath.Join(d.Home, "bus", p+".log")
		use, remote, err := store.RemoteCopy(log)
		if err != nil {
			unread(key, "the remote-copy marker of bet "+p+" ("+log+".remote): "+err.Error())
			continue
		}
		if remote {
			unread(key, "bet "+p+": its live bus is on another box ("+p+".log.remote: "+use+"), so this Mac cannot judge it")
			continue
		}
		lines, found, err := busLines(d.Home, p+":")
		if err == nil && !found {
			err = os.ErrNotExist
		}
		if err != nil {
			unread(key, "the bus of bet "+p+" ("+log+"): "+err.Error())
			continue
		}
		var commit time.Time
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
			g, err := goal.ReadGoal(expandHome(f))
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
			if at, ok := typed[sk]; ok && since.After(at) { // a line or commit after the last alarm: a new stall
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
