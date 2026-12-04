package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/sessionstate"
)

// asksBack are the types whose sender waits for an answer: one posted by a role nobody can reach is said loudly.
var asksBack = map[string]bool{"NEED": true, "NEED-OWNER": true, "ASK": true}

// fileSender makes sure an answer to the sender of a posted line can reach it (12-04: sku-96965:lead and synapse:lead
// ran as T3 threads started by hand, never filed, so DECISIONs to them were not handed to their threads and an ASK said
// "no live session"). A lead with no role file that posts on its own project's bus from a T3 thread (T3CODE_THREAD_ID,
// CLAUDE_CODE_SESSION_ID in its env) is filed to that thread: a thread started by hand runs one project's lead, and
// that is the one shape filed without a person. Any other role (a subagent's, a tool's, a crius:* name, a role on
// another bus) could be a process inside someone else's thread, so it is only said, with the command that files it. A
// thread already filed as another role is left alone. Only said: the line is posted and the exit code stays.
func fileSender(home, log, typ, from string, now time.Time, stderr io.Writer) {
	project, role, _ := strings.Cut(from, ":")
	if project == "crius" {
		return // Crius's own names: its lead, its tools and its build roles are filed, or are no thread
	}
	roles := filepath.Join(home, "roles")
	_, err := sessionstate.ReadRole(roles, project, role)
	if err == nil {
		return // filed
	}
	why := fmt.Sprintf("it has no role file in %s", roles)
	if !errors.Is(err, fs.ErrNotExist) {
		why = fmt.Sprintf("its role file does not read (%v)", err)
	} else if thread := os.Getenv("T3CODE_THREAD_ID"); thread == "" {
		why += " and this post came from no T3 thread"
	} else if role != "lead" || logProject(log) != project {
		why += fmt.Sprintf(" and only a lead posting on its own bus (%s.log) is filed by itself", project)
	} else {
		s, err := sessionstate.FileThread(home, project, role, thread, os.Getenv("CLAUDE_CODE_SESSION_ID"), now, false)
		if err == nil {
			fmt.Fprintf(stderr, "bus-post: filed %s as T3 thread %s (session %s): answers to it now reach this thread\n",
				from, thread, s.SessionID)
			return
		}
		fmt.Fprintf(stderr, "bus-post: %s was not filed to this thread: %v\n", from, err)
		why += " and it could not be filed to this thread"
	}
	if asksBack[typ] && os.Getenv("TMUX") == "" { // a tmux window <project>:<role> is reached by its name (tmux.go)
		fmt.Fprintf(stderr, "bus-post: posted, but answers to %s will not reach it: %s. File it: crius-spawn -adopt %s %s "+
			"<thread id>\n", from, why, project, role)
	}
}
