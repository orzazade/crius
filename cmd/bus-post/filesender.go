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
// "no live session"). A sender with no role file that posts from a T3 thread (T3CODE_THREAD_ID, CLAUDE_CODE_SESSION_ID
// in its env) is filed to that thread: the post itself is the certain match. A thread already filed as another role is
// left alone. A NEED, NEED-OWNER or ASK from a sender that stays with no role file says so, and how to file it. Only
// said: the line is posted and the exit code stays.
func fileSender(home, typ, from string, now time.Time, stderr io.Writer) {
	project, role, _ := strings.Cut(from, ":")
	if from == "crius:lead" {
		return
	}
	roles := filepath.Join(home, "roles")
	if _, err := sessionstate.ReadRole(roles, project, role); !errors.Is(err, fs.ErrNotExist) {
		return // filed (or a file that does not read, which is not ours to replace)
	}
	why := "this post came from no T3 thread"
	if thread := os.Getenv("T3CODE_THREAD_ID"); thread != "" {
		s, err := sessionstate.FileThread(home, project, role, thread, os.Getenv("CLAUDE_CODE_SESSION_ID"), now, false)
		if err == nil {
			fmt.Fprintf(stderr, "bus-post: filed %s as T3 thread %s (session %s): answers to it now reach this thread\n",
				from, thread, s.SessionID)
			return
		}
		fmt.Fprintf(stderr, "bus-post: %s has no role file and was not filed to this thread: %v\n", from, err)
		why = "it could not be filed to this thread"
	}
	if asksBack[typ] && os.Getenv("TMUX") == "" { // a tmux window <project>:<role> is reached by its name (tmux.go)
		fmt.Fprintf(stderr, "bus-post: posted, but answers to %s will not reach it: it has no role file in %s and %s. "+
			"File it: crius-spawn -adopt %s %s <thread id>\n", from, roles, why, project, role)
	}
}
