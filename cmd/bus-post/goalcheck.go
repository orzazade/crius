package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/orzazade/crius/internal/goal"
	"github.com/orzazade/crius/internal/ingest"
	"github.com/orzazade/crius/internal/redact"
	"github.com/orzazade/crius/internal/store"
)

// goalAlert tells a lead, after its DONE is posted, that the goal report cannot read its GOAL block (RULES 3.1): one
// ALERT from crius:bus-post to the lead on the same bus, with the parser's line, why and fix, and the long form on
// stderr. The 12-05 18:00 goal report could not read 14 leads' GOAL blocks, and Crius nudged two leads by hand three
// times: the format was checked only at report time, hours after the lead wrote it. The DONE itself is never held: it
// records a real completion, and report formatting must not stop that (crius-judge VERDICT cause 3, 12-06). The block is
// read through ingest.ReadGoal, as the digest reads it (the digest lists the lead as UNREADABLE until it is fixed), so a
// block the digest reads draws no ALERT. A role not in leads, and a home with no projects.toml, are not checked; a status
// file that cannot be read draws its own ALERT, and a projects.toml that cannot be read is said on stderr: never a silent
// pass.
func goalAlert(home, log, from string, now time.Time, stderr io.Writer) {
	short, long := goalProblem(home, from, now)
	if long != "" {
		fmt.Fprintf(stderr, "bus-post: posted, but %s\n", long)
	}
	if short == "" {
		return
	}
	if err := appendAlert(log, from, now, short); err != nil {
		fmt.Fprintf(stderr, "bus-post: could not post the GOAL block ALERT to %s on %s: %v\n", from, log, err)
		return
	}
	fmt.Fprintf(stderr, "bus-post: posted an ALERT to %s on %s about its GOAL block\n", from, log)
}

// goalProblem says why the goal report cannot read from's GOAL block: short for the bus (the fix first, the path last, as
// a line over the limit is cut), long for stderr. Both are "" when it can, or when from is no listed lead; short is ""
// alone when projects.toml cannot be read.
func goalProblem(home, from string, now time.Time) (short, long string) {
	leads, err := ingest.Leads(home)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ""
	}
	if err != nil {
		// Said only, no ALERT: who is a lead is not known, and a member that cannot fix projects.toml would be woken by it
		// on every DONE (review P2). The digest fails on the same file, loudly.
		why := strings.TrimSuffix(err.Error(), ".")
		return "", "the goal report cannot read projects.toml, so it counts no lead's GOAL block: " + why + ". Fix projects.toml"
	}
	for _, l := range leads {
		if !strings.EqualFold(l.Name, from) {
			continue
		}
		// The report reads a git: lead's committed copy, so a fix counts once it is committed there.
		where, then, entry := l.StatusFile, "", "the path in projects.toml leads, or create the file"
		if l.Repo != "" {
			rev, file, _ := strings.Cut(l.StatusFile, ":")
			where = l.Repo + " " + l.StatusFile
			then = "; commit it so " + rev + " holds the fix (and push, when " + rev + " is a remote branch: the report reads " +
				file + " there, not the checkout)"
			entry = "the git: entry in projects.toml leads (git:<repo>#<rev>:<path>)"
		}
		_, err := ingest.ReadGoal(l)
		why := strings.TrimSuffix(fmt.Sprint(err), ".")
		var u *goal.Unreadable
		switch {
		case err == nil:
			return "", ""
		case errors.As(err, &u):
			fix := strings.ReplaceAll(u.Fix, "YYYY-MM-DD HH:MM", now.Format("2006-01-02 15:04"))
			return fmt.Sprintf("the goal report cannot count your DONE: GOAL block line %d: %s. Fix: %s%s. Form: docs/RULES.md §3.1 "+
					"(the parser stops at the first problem). File: %s", u.Line, u.Why, fix, then, where),
				fmt.Sprintf("the goal report cannot read %s's GOAL block, so it cannot count this DONE: %s. Fix: %s%s. The form "+
					"is in docs/RULES.md §3.1; the parser stops at the first problem", from, why, fix, then)
		case errors.Is(err, goal.ErrLost):
			s := fmt.Sprintf("the goal report cannot count your DONE: no GOAL block (LOST). Fix: put the GOAL block of "+
				"docs/RULES.md §3.1 at the top of %s%s", where, then)
			return s, s
		default:
			return "the goal report cannot count your DONE: it cannot read the status file projects.toml lists for you. " +
					"Fix " + entry + ": " + why,
				"the goal report cannot read the status file projects.toml lists for " + from + ": " + why + ". Fix " + entry
		}
	}
	return "", ""
}

// appendAlert appends one ALERT from crius:bus-post to the lead on log, under the bus lock, cut to the bus limit.
func appendAlert(log, to string, now time.Time, text string) error {
	if r := []rune(text); len(r) > store.MaxLen {
		text = string(r[:store.MaxLen-1]) + "…"
	}
	text, _ = redact.Redact(text) // as watchdog.PostOn: a projects.toml or git error can quote a value
	line, err := store.FormatLine("ALERT", "crius", "bus-post", text, to, now)
	if err != nil {
		return err
	}
	f, err := store.OpenBus(log, os.O_WRONLY, 0) // OpenBus appends
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
