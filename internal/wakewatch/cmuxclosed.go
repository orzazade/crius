package wakewatch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/watchdog"
)

// cmuxNoSocket is what cmux prints when its app is not running at all (12-01 23:32, live: "Error: No live cmux socket
// found. Tried: …"). That is a state, cmux closed, not a failed look: no read will work until the owner opens the app.
// Every other cmux error (a timeout, a bad answer) is still a failed look and still said.
const cmuxNoSocket = "No live cmux socket found"

// CmuxClosed says whether err is cmux saying its app is closed.
func CmuxClosed(err error) bool { return err != nil && strings.Contains(err.Error(), cmuxNoSocket) }

// cmuxRoleWindow: a role lives in cmux when its current session ran in a cmux tab and spoke this recently. Old role
// files of teams long gone (12-01: 100+ quotes roles from November) do not make a closed cmux news.
const cmuxRoleWindow = 24 * time.Hour

// cmuxMark is the file that says this close was told to Crius; it goes once cmux answers again.
func cmuxMark(home string) string { return filepath.Join(home, "state", "cmux-closed") }

// cmuxRoles gives each role, as project:role, that lives in cmux: a role file in home/roles of a watched, unparked team
// whose current session ran in a cmux tab (no T3 thread), was not closed on purpose and had an event within
// cmuxRoleWindow (the later of the role file's time and its session file's last event). A role file that does not read is an error: not knowing is never "no role".
func cmuxRoles(home string, now time.Time) ([]string, error) {
	dir := filepath.Join(home, "roles")
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	watch, _ := watched(home)   // unreadable: every team is watched (Run says why)
	park, _ := readParked(home) // unreadable: none is parked (Run says why)
	var out []string
	var failed []error
	for _, f := range files {
		project, role, _ := strings.Cut(strings.TrimSuffix(filepath.Base(f), ".json"), ".")
		if !watch.has(project) || park.has(project+":"+role, project) {
			continue
		}
		r, err := sessionstate.ReadRole(dir, project, role)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		// the role file is written when a session takes the role; its session file holds its last event (review of
		// 5f2527c, P1-2: a role started two days ago that spoke a minute ago lives in cmux)
		if r.Surface == "" || roleThread(home, r) != "" {
			continue
		}
		last := r.Time
		if cur, err := sessionstate.Read(filepath.Join(home, "sessions"), r.SessionID); err == nil && cur.Time.After(last) {
			last = cur.Time
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
			continue
		}
		if now.Sub(last) > cmuxRoleWindow {
			continue
		}
		if closed, err := sessionstate.IsClosed(dir, project, role, r.SessionID); err != nil {
			failed = append(failed, err)
			continue
		} else if closed {
			continue
		}
		out = append(out, project+":"+role)
	}
	slices.Sort(out)
	return out, errors.Join(failed...)
}

// CmuxGone is called by a watch whose cmux read found cmux closed; the watch then skips its cmux work quietly. When a
// role lives in cmux (cmuxRoles) it posts one ALERT on Crius's bus per close, kept in cmuxMark; with none it says
// nothing. It gives an error when it could not tell or could not post: that is said by the caller, loudly.
func CmuxGone(home string, now time.Time) error {
	mark := cmuxMark(home)
	if _, err := os.Stat(mark); err == nil {
		return nil // this close was told
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	roles, err := cmuxRoles(home, now)
	if err != nil {
		return fmt.Errorf("cmux is closed, and which roles live in it is unknown: %w", err)
	}
	if len(roles) == 0 {
		return nil
	}
	f, err := os.OpenFile(mark, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil // another watch told it this minute
	} else if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "%s %s\n", now.Format(time.RFC3339), strings.Join(roles, " "))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(mark)
		return werr
	}
	if err := watchdog.Post(home, now, "cmux is closed (no live cmux socket) while "+strings.Join(roles, ", ")+
		" lived in it: open cmux and resume them, or crius-spawn -close each that ended on purpose"); err != nil {
		os.Remove(mark) // not told: the next run tries again
		return err
	}
	return nil
}

// cmuxTold gives the roles the told close named (cmuxMark), as project:role; none when no close is told.
func cmuxTold(home string) map[string]bool {
	b, err := os.ReadFile(cmuxMark(home))
	if err != nil {
		return nil // no mark: no close told; a mark that does not read holds nothing back
	}
	out := map[string]bool{}
	for i, f := range strings.Fields(string(b)) {
		if i > 0 { // the first word is when it was told
			out[f] = true
		}
	}
	return out
}

// CmuxBack is called by a watch whose cmux read worked: when the close was told (cmuxMark), it posts one INFO that cmux
// is back and removes the mark. One caller claims the mark by renaming it; an INFO that is not posted puts it back, so
// the next run tries again.
func CmuxBack(home string, now time.Time) error {
	mark := cmuxMark(home)
	claim := fmt.Sprintf("%s.back-%d", mark, os.Getpid())
	if err := os.Rename(mark, claim); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := watchdog.PostOn(home, "crius", "INFO", "crius:watchdog", "crius", now, "cmux is back: its tabs answer again"); err != nil {
		if rerr := os.Rename(claim, mark); rerr != nil {
			return fmt.Errorf("%w; and its mark %s could not be put back: %v", err, mark, rerr)
		}
		return err
	}
	return os.Remove(claim)
}
