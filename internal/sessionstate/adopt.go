package sessionstate

// A T3 Code thread started by hand (t3_thread_launch, delegate_task) with a free title ("Synapse: port to Rust …") is
// filed by crius-hook under role "unknown": its title has no "<project> · <role>". It then has no role file, so bus-post
// hands it no answer and says its role has no live session (12-04: sku-96965:lead and synapse:lead). FileThread files
// such a thread as a role without touching the thread: bus-post when the thread posts as the role, crius-spawn -adopt by
// hand.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ThreadRole gives the role (project:role) whose file names thread as its thread, "" when none does. A role's thread is
// its current session's, else the one in its role file, as bus-post reads it. A role file that does not read is skipped.
func ThreadRole(home, thread string) (string, error) {
	if thread == "" {
		return "", nil
	}
	roles := filepath.Join(home, "roles")
	entries, err := os.ReadDir(roles)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || strings.HasPrefix(name, ".") || e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(roles, e.Name()))
		if err != nil {
			continue
		}
		var s State
		if json.Unmarshal(b, &s) != nil || s.Project == "" || s.Role == "" {
			continue
		}
		th := s.Thread
		if cur, err := Read(filepath.Join(home, "sessions"), s.SessionID); err == nil && cur.Thread != "" {
			th = cur.Thread
		}
		if th == thread {
			return s.Project + ":" + s.Role, nil
		}
	}
	return "", nil
}

// ThreadSession gives the session file of the session that runs in thread: sessionID's when its file names thread,
// else the newest session file that names it.
func ThreadSession(home, thread, sessionID string) (State, error) {
	dir := filepath.Join(home, "sessions")
	if sessionID != "" {
		if s, err := Read(dir, sessionID); err == nil && s.Thread == thread {
			return s, nil
		}
	}
	ss, err := List(dir)
	var best State
	for _, s := range ss {
		if s.Thread == thread && (best.SessionID == "" || s.Time.After(best.Time)) {
			best = s
		}
	}
	if best.SessionID == "" {
		if err != nil {
			return State{}, fmt.Errorf("no session file in %s names thread %s (%w)", dir, thread, err)
		}
		return State{}, fmt.Errorf("no session file in %s names thread %s", dir, thread)
	}
	return best, nil
}

// FileThread makes the session that runs in thread (see ThreadSession) the current session of project:role, holding the
// role's lock. A thread is one role: one already filed as another role is refused, naming that role's file. With replace
// false it writes only when the role has no file; with replace true it still refuses a role filed to a cmux tab whose
// session is not closed (crius-hook keeps the role for that tab), and takes the session out of the role's closed mark. The file is read back: a role another session took first is an error. It
// gives the state written.
func FileThread(home, project, role, thread, sessionID string, now time.Time, replace bool) (State, error) {
	if thread == "" {
		return State{}, errors.New("no thread id")
	}
	roles := filepath.Join(home, "roles")
	unlock, err := LockRole(roles, project, role)
	if err != nil {
		return State{}, err
	}
	defer unlock()
	if other, err := ThreadRole(home, thread); err != nil {
		return State{}, err
	} else if op, or, _ := strings.Cut(other, ":"); other != "" && other != project+":"+role {
		p, _ := RolePath(roles, op, or)
		return State{}, fmt.Errorf("thread %s is already filed as %s (%s): close that role or remove its file first",
			thread, other, p)
	}
	if cur, err := ReadRole(roles, project, role); err == nil && (cur.Workspace != "" || cur.Surface != "") {
		if closed, cerr := IsClosed(roles, project, role, cur.SessionID); cerr != nil {
			return State{}, cerr
		} else if !closed {
			return State{}, fmt.Errorf("%s:%s is filed to cmux tab %s %s (session %s), which crius-hook keeps for it: "+
				"close the role first (crius-spawn -close %s %s)", project, role, cur.Workspace, cur.Surface, cur.SessionID,
				project, role)
		}
	}
	s, err := ThreadSession(home, thread, sessionID)
	if err != nil {
		return State{}, err
	}
	s.Project, s.Role, s.Thread = project, role, thread
	s.Filed, s.Started, s.StartedBound = s.Config, now, false
	s.Waits, s.Opened = nil, nil
	if err := WriteRole(roles, s, replace); err != nil {
		return State{}, err
	}
	if replace {
		if err := OpenRole(roles, project, role, s.SessionID); err != nil {
			return State{}, err
		}
	}
	got, err := ReadRole(roles, project, role)
	if err != nil {
		return State{}, err
	}
	if got.SessionID != s.SessionID || got.Thread != thread {
		return State{}, fmt.Errorf("%s:%s was filed by session %s (thread %q) first", project, role, got.SessionID, got.Thread)
	}
	return got, nil
}
