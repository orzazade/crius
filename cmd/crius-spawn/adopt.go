package main

// -adopt files a T3 Code thread that already runs as a role, without touching the thread; -unfiled lists the roles that
// posted on a bus today with no role file, and the thread that posted as each (12-04: sku-96965:lead and synapse:lead
// ran as threads started by hand; their answers went nowhere, and finding sku's thread by title took 15 min).
// bus-post files such a thread itself at its next post (cmd/bus-post/filesender.go); these are for one that has not
// posted since, and for the morning check.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/sessionstate"
)

// adopt reads thread back with show (it must exist in T3), then files it as project:role, replacing the role's file.
func adopt(home, project, role, thread string, show func(id string) error, now time.Time, out io.Writer) error {
	if err := show(thread); err != nil {
		return fmt.Errorf("T3 thread %s does not read back, nothing filed: %w", thread, err)
	}
	prev, perr := sessionstate.ReadRole(filepath.Join(home, "roles"), project, role)
	s, err := sessionstate.FileThread(home, project, role, thread, "", now, true)
	if err != nil {
		return err
	}
	was := "no role file before"
	if perr == nil {
		was = fmt.Sprintf("was session %s, thread %q", prev.SessionID, prev.Thread)
	}
	fmt.Fprintf(out, "OK %s %s filed: T3 thread %s, session %s (%s)\n", project, role, thread, s.SessionID, was)
	return nil
}

var busSender = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}Z?) ([A-Z][A-Z-]*) ([a-z0-9][a-z0-9-]*:[a-z0-9][a-z0-9-]*) ->`)

// sent is a sender's latest line in the window, and whether one of its lines asked for an answer (NEED, NEED-OWNER, ASK).
type sent struct {
	at    time.Time
	stamp string
	log   string
	asked bool
}

// listUnfiled prints one line per role that posted on a bus in home/bus in the last window with no role file: the one T3
// thread on this Mac whose transcript (under user's ~/.claude*) ran bus-post as it, with the -adopt line that files it;
// or, loudly, that several did, or that none did for a sender that asked for an answer. It files nothing, and gives how
// many it printed.
func listUnfiled(home, user string, now time.Time, window time.Duration, out io.Writer) (int, error) {
	logs, err := filepath.Glob(filepath.Join(home, "bus", "*.log"))
	if err != nil {
		return 0, err
	}
	since := now.Add(-window)
	senders := map[string]sent{}
	for _, l := range logs {
		if err := eachLine(l, func(line string) {
			m := busSender.FindStringSubmatch(line)
			if m == nil {
				return
			}
			loc := now.Location()
			if strings.HasSuffix(m[1], "Z") {
				loc = time.UTC
			}
			at, err := time.ParseInLocation("2006-01-02T15:04", strings.TrimSuffix(m[1], "Z"), loc)
			if err != nil || at.Before(since) {
				return
			}
			s, asked := senders[m[3]], m[2] == "NEED" || m[2] == "NEED-OWNER" || m[2] == "ASK"
			if at.After(s.at) {
				s.at, s.stamp, s.log = at, m[1], filepath.Base(l)
			}
			s.asked = s.asked || asked
			senders[m[3]] = s
		}); err != nil {
			return 0, err
		}
	}
	var names []string
	for n := range senders {
		p, r, _ := strings.Cut(n, ":")
		if _, err := sessionstate.ReadRole(filepath.Join(home, "roles"), p, r); errors.Is(err, fs.ErrNotExist) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		fmt.Fprintf(out, "no unfiled roles: every sender on %d bus logs since %s has a role file\n", len(logs), since.Format("2006-01-02T15:04"))
		return 0, nil
	}
	// the unfiled threads: a session file naming a thread no role is filed as
	ss, lerr := sessionstate.List(filepath.Join(home, "sessions"))
	if lerr != nil && !errors.Is(lerr, sessionstate.ErrDamaged) {
		return 0, lerr
	}
	type cand struct {
		s    sessionstate.State
		cmds string // the Bash commands the session ran, one per line: a brief or a delivered line that quotes a
		// bus-post command is no post (review P2-5)
	}
	var cands []cand
	for _, s := range ss {
		if s.Thread == "" || s.Time.Before(since) {
			continue
		}
		if r, err := sessionstate.ThreadRole(home, s.Thread); err != nil {
			return 0, err
		} else if r != "" {
			continue
		}
		paths, _ := filepath.Glob(filepath.Join(user, ".claude*", "projects", "*", s.SessionID+".jsonl"))
		if len(paths) == 0 {
			fmt.Fprintf(out, "NOT READ: session %s (thread %s) has no transcript under %s/.claude*/projects\n", s.SessionID, s.Thread, user)
			continue
		}
		for _, p := range paths {
			b, err := os.ReadFile(p)
			if err != nil {
				fmt.Fprintf(out, "NOT READ: %s: %v\n", p, err)
				continue
			}
			cands = append(cands, cand{s, bashCommands(b)})
		}
	}
	printed := 0
	for _, n := range names {
		post := regexp.MustCompile(`(?m)\bbus-post\s+(?:--at\s+\S+\s+)?\S+\s+[A-Z][A-Z-]*\s+['"]?` + regexp.QuoteMeta(n) + `['"]?\s`)
		var threads []string
		var by sessionstate.State
		for _, c := range cands {
			if post.MatchString(c.cmds) && !slices.Contains(threads, c.s.Thread) {
				threads, by = append(threads, c.s.Thread), c.s
			}
		}
		if len(threads) == 0 && !senders[n].asked {
			continue // a watcher or a tool that posts INFO and ALERT waits for no answer
		}
		p, r, _ := strings.Cut(n, ":")
		printed++
		switch len(threads) {
		case 0:
			fmt.Fprintf(out, "UNFILED %s: posted at %s on %s, but no T3 thread on this Mac posted as it (a tab named "+
				"otherwise, another machine, or its session file is gone): answers to it reach nobody\n", n, senders[n].stamp, senders[n].log)
		case 1:
			fmt.Fprintf(out, "UNFILED %s: T3 thread %s (session %s) posted as it. File it: crius-spawn -adopt %s %s %s\n",
				n, by.Thread, by.SessionID, p, r, by.Thread)
		default:
			fmt.Fprintf(out, "UNFILED %s: %d T3 threads posted as it (%s), not certain which holds it: read each with "+
				"t3 thread show, then crius-spawn -adopt %s %s <thread id>\n", n, len(threads), strings.Join(threads, ", "), p, r)
		}
	}
	return printed, nil
}

func eachLine(path string, f func(string)) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		f(sc.Text())
	}
	return sc.Err()
}

// bashCommands gives the commands of the Bash tool calls in a Claude Code transcript (JSON lines), one per line.
func bashCommands(transcript []byte) string {
	var out strings.Builder
	for _, line := range bytes.Split(transcript, []byte("\n")) {
		if !bytes.Contains(line, []byte(`"tool_use"`)) {
			continue
		}
		var rec struct {
			Message struct {
				Content []struct {
					Type  string `json:"type"`
					Name  string `json:"name"`
					Input struct {
						Command string `json:"command"`
					} `json:"input"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		for _, c := range rec.Message.Content {
			if c.Type == "tool_use" && c.Name == "Bash" {
				out.WriteString(c.Input.Command + "\n")
			}
		}
	}
	return out.String()
}
