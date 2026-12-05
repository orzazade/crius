package quota

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Limit is the 7d share at which crius-spawn stops starting sessions on a Max account (owner 10-28 23:5x).
const Limit = 95

// Pick is the Max account a new session starts on, the config folder to start it in, and why (owner 10-28 23:5x, and
// 12-05: every Max account is equal, none is held back): of the rows with plan max (want "max"), the one whose week
// resets soonest, as quota left at a reset is lost, until its 7d share reaches Limit (or the project's pause_at, when
// lower); or the row named want. A folder counts when it is signed in and its projects/ is root, the persona's
// transcript folder (an aitch link of the persona's folder). A row whose newest reading is from a week that has since
// reset is unknown, like a row no line measured: the reading says nothing about this week, which another machine may
// have spent (11-21: the Mac read max3 as "a new week, 0%" while the Legion saw it at 96%). An unknown row is picked only
// when no measured row has room, and why says so. One full (Room) or at the limit is passed over, and when every row is,
// Pick says which and at what share. With no row that has such a folder and want "max", Pick returns "", and the launch
// is refused (launch.Run).
//
// When no row with a folder of this persona has measured room (each is at its limit, or the only one left is unsure), a
// row measured with room takes the session in a folder of another persona (11-24: crius, persona personal, had a folder
// only on max1, and every pick was refused while max3 sat at 44%). The persona's own folder comes first while one of its
// rows has measured room, as a session in another persona's folder reads that persona's rules.
func Pick(r *Report, as *Accounts, root, want string, pauseAt int) (name, dir, why string, err error) {
	if as == nil {
		as = &Accounts{}
	}
	name, dir, why, err = pick(r, as, root, want, pauseAt)
	blind := name != "" && strings.Contains(why, PickedBlind)
	if want != "max" || !errors.Is(err, errAllFull) && !blind {
		return name, dir, why, err
	}
	n, d, w, e := pick(r, as, anyPersona, want, pauseAt)
	switch {
	case e != nil && !errors.Is(e, errAllFull):
		return "", "", "", e // a folder that cannot be read is not "no room" (review 11-24)
	case blind && (n == "" || e != nil || strings.Contains(w, PickedBlind)):
		return name, dir, why, nil // no row anywhere has measured room: the persona's own unsure one
	case n == "":
		return "", "", "", err
	}
	return n, d, w + "; no Max account has a folder under " + root + " with room, so its transcript goes under " +
		samePath(filepath.Join(d, "projects")), nil
}

// Sees says whether a session in the config folder dir writes its transcripts under root: dir's projects/ is root, links
// resolved. claude --resume finds a session only from a folder that sees its transcript (crius-spawn -move, 11-24).
func Sees(dir, root string) bool { return samePath(filepath.Join(dir, "projects")) == samePath(root) }

// errAllFull is pick's error when every Max row with a folder under root is at its limit; Pick tries another persona's
// folder only on it.
var errAllFull = errors.New("every Max account is at its limit")

// anyPersona as pick's root takes a row's first signed-in folder that has a projects/ folder, of whatever persona.
const anyPersona = "\x00any persona"

// Standing is how one login's week reads against limit (a 7d share): "room"; "full", when Room says full (a 5h window at
// 100% too) or the 7d share is at limit; or "unsure", when no line measured it, its newest reading is from a week that
// has since reset, or Room cannot tell (an old reading spent past since, 11-21; an old one at 90% or more, as it may be at
// the limit now; a top share not measured; a reading ahead of the clock). One at the limit is full at any age. why is the
// share ("7d 40%", ", 5h 100%" added when full by it) or what is unknown ("" when never measured); v is the login's
// view, nil when never measured. Pick, the PAUSE guard and quota --room read each login by it, from one report
// (WithHosts), so the three agree; an unsure login has room for none of them (Crius 11-21), and only Pick still tries
// one, when no measured row has room.
func Standing(r *Report, login string, limit int) (state, why string, v *Report) {
	v = r.Account(login)
	switch {
	case v == nil || v.Ended.IsZero() && v.Reset.IsZero():
		return "unsure", "", nil
	case !v.Ended.IsZero():
		return "unsure", unknownWeek(v), v
	}
	share := fmt.Sprintf("7d %.0f%%", math.Floor(v.SevenPct))
	verdict, reason := Room(v)
	switch {
	case verdict == "full" || v.SevenPct >= float64(limit):
		if v.FivePct >= 100 {
			share += ", 5h 100%"
		}
		return "full", share, v
	case verdict == "unknown":
		return "unsure", reason, v
	}
	return "room", share, v
}

// unknownWeek says why a row whose newest reading is from an earlier week (v.Ended set) has no known share.
func unknownWeek(v *Report) string { return "no reading since its week reset " + when(v.Ended) }

// PickedBlind is in Pick's why when it picked an unsure row, as no measured one had room.
const PickedBlind = "picked as no measured account has room"

// pick is Pick over the rows of as, in the persona whose transcript folder is root (anyPersona: any).
func pick(r *Report, as *Accounts, root, want string, pauseAt int) (name, dir, why string, err error) {
	limit := 100 // a row asked for by name may spend its last 5% on purpose
	if want == "max" {
		limit = Limit
	}
	if pauseAt > 0 && pauseAt < limit {
		limit = pauseAt
	}
	rows := as.Rows
	if want != "max" {
		rows = nil
		for _, a := range as.Rows {
			if a.Name == want && a.Plan == "max" {
				rows = []Acct{a}
			}
		}
		if rows == nil {
			return "", "", "", fmt.Errorf("accounts.toml has no Max account %s", want)
		}
	}
	type pick struct {
		name, dir, share string
		reset            time.Time
		rank             int // unsure rows: 0 read under 90%, 1 not read this week, 2 read at 90% or more
	}
	var best, blind *pick
	var full, unmeasured []string
	for _, a := range rows {
		d, err := linked(a, root)
		if err != nil {
			return "", "", "", err
		}
		if a.Plan != "max" || d == "" {
			continue
		}
		p := pick{name: a.Name, dir: d}
		switch st, why, v := Standing(r, a.Login, limit); st {
		case "unsure": // tried only when no measured row has room
			if why == "" {
				unmeasured = append(unmeasured, a.Name)
			} else {
				unmeasured = append(unmeasured, a.Name+" ("+why+")")
			}
			// Of the unsure rows: first one read this week under 90%, then one whose share this week is not known (never
			// read, or its week reset since), then one read this week at 90% or more (a share only rises); within a rank,
			// the soonest reset (a reset does not age; one not known comes last).
			p.share, p.rank = why, 1
			if v != nil && v.Ended.IsZero() {
				p.reset = v.Reset
				if p.rank = 2; v.SevenPct < 90 && v.FivePct < 90 {
					p.rank = 0
				}
			}
			if blind == nil || p.rank < blind.rank ||
				p.rank == blind.rank && !p.reset.IsZero() && (blind.reset.IsZero() || p.reset.Before(blind.reset)) {
				blind = &p
			}
			continue
		case "full":
			full = append(full, a.Name+" "+why)
			continue
		default:
			p.reset, p.share = v.Reset, why
		}
		if best == nil || p.reset.Before(best.reset) {
			best = &p
		}
	}
	var notes []string
	if full != nil {
		notes = append(notes, "passed over: "+strings.Join(full, ", "))
	}
	switch {
	case best != nil && want != "max":
		return best.name, best.dir, fmt.Sprintf("account %s as asked: %s, resets %s", best.name, best.share, when(best.reset)), nil
	case best != nil:
		if unmeasured != nil {
			notes = append(notes, "quota unknown: "+strings.Join(unmeasured, ", "))
		}
		why = fmt.Sprintf("account %s: resets %s, the soonest under %d%% (%s)", best.name, when(best.reset), limit, best.share)
		if notes != nil {
			why += "; " + strings.Join(notes, "; ")
		}
		return best.name, best.dir, why, nil
	case blind != nil:
		why = fmt.Sprintf("account %s: quota not measured yet, so its share and reset are unknown", blind.name)
		if blind.share != "" {
			why = fmt.Sprintf("account %s: quota unsure (%s)", blind.name, blind.share)
		}
		if want == "max" {
			why += "; " + PickedBlind
		}
		if notes != nil {
			why += "; " + strings.Join(notes, "; ")
		}
		return blind.name, blind.dir, why, nil
	case want != "max" && full != nil:
		return "", "", "", fmt.Errorf("%s is at its limit: %s", want, strings.TrimPrefix(full[0], want+" "))
	case want != "max":
		return "", "", "", fmt.Errorf("%s has no folder linked to %s and signed in", want, root)
	case full != nil:
		return "", "", "", fmt.Errorf("%w: %s", errAllFull, strings.Join(full, ", "))
	}
	return "", "", "", nil
}

// linked is the first of the row's folders that is signed into the row's login and whose projects/ is root; "" if
// none is.
func linked(a Acct, root string) (string, error) {
	if a.Login == "" {
		return "", nil
	}
	for _, d := range a.Dirs {
		p := filepath.Join(d, "projects")
		if root == anyPersona {
			if fi, err := os.Stat(p); err != nil || !fi.IsDir() { // not set up for any persona
				continue
			}
		} else if !Sees(d, root) {
			continue
		}
		l, err := LoginOf(d)
		if err != nil {
			return "", err
		}
		if l == a.Login {
			return d, nil
		}
	}
	return "", nil
}
