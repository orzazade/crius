package main

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/goal"
	"github.com/orzazade/crius/internal/ingest"
)

// goalReadable holds a lead's DONE to its GOAL block (RULES 3.1): a DONE from a role that projects.toml lists in its
// project's leads is refused while the digest could not read that role's status file. The 12-05 18:00 goal report could
// not read 14 leads' GOAL blocks, and Crius nudged two leads by hand three times: the format was checked only at
// report time, hours after the lead wrote it. It reads the block through ingest.ReadGoal, as the digest does, so a block
// the digest reads is never refused here. A role not in leads, and a home with no projects.toml, are not checked; a
// status file that cannot be read, or a projects.toml that cannot be, is refused by name, never passed.
func goalReadable(home, from string, now time.Time) error {
	leads, err := ingest.Leads(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("a DONE from %s is checked against its GOAL block, but projects.toml cannot be read: %v", from, err)
	}
	for _, l := range leads {
		if !strings.EqualFold(l.Name, from) {
			continue
		}
		// The report reads a git: lead's committed copy, so a fix counts once it is committed there.
		where, then, entry := l.StatusFile, "then post the DONE again", "the path in projects.toml leads, or create the file"
		if l.Repo != "" {
			rev, file, _ := strings.Cut(l.StatusFile, ":")
			where = l.Repo + " " + l.StatusFile
			then = "commit it so " + rev + " holds the fix (and push, when " + rev + " is a remote branch: the report reads " + file + " there, not the checkout), then post the DONE again"
			entry = "the git: entry in projects.toml leads (git:<repo>#<rev>:<path>)"
		}
		_, err := ingest.ReadGoal(l)
		why := strings.TrimSuffix(fmt.Sprint(err), ".")
		var u *goal.Unreadable
		switch {
		case err == nil:
			return nil
		case errors.As(err, &u):
			fix := strings.ReplaceAll(u.Fix, "YYYY-MM-DD HH:MM", now.Format("2006-01-02 15:04"))
			return fmt.Errorf("the goal report cannot read %s's GOAL block, so this DONE is held until it can: %s. "+
				"Fix: %s. The form is in docs/RULES.md §3.1; the parser stops at the first problem, so fix the block, %s",
				from, why, fix, then)
		case errors.Is(err, goal.ErrLost):
			return fmt.Errorf("%s has no GOAL block (the goal report says LOST), so this DONE is held: put the GOAL "+
				"block of docs/RULES.md §3.1 at the top of it, %s", where, then)
		default:
			return fmt.Errorf("a DONE from %s is checked against its GOAL block, but bus-post cannot read the status "+
				"file projects.toml lists for it: %s. Fix %s", from, why, entry)
		}
	}
	return nil
}
