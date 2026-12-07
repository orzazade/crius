package main

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/guard"
	"github.com/orzazade/crius/internal/ownerqueue"
)

// allowGuarded turns the owner's "Allow once" on a guard card (a NEED-OWNER line tagged [guard gID], posted by
// crius-hook when it refused a destructive command) into the one-time allow that command needs. Any other answer, or
// an answer not by the owner, writes nothing. A failure is an error: the session waits on this allow.
func allowGuarded(out io.Writer, home string, now time.Time, id, text, by string) error {
	if by != "owner" || !strings.EqualFold(strings.TrimSpace(text), guard.AllowAnswer) {
		return nil
	}
	q, err := ownerqueue.List(home, now)
	if err != nil {
		return fmt.Errorf("answer saved, but the guard allow was not written: %w", err)
	}
	i := slices.IndexFunc(q.Rows, func(r ownerqueue.Row) bool { return r.ID == id })
	if i < 0 {
		return fmt.Errorf("answer saved, but row %s is gone: no guard allow written", id)
	}
	gid, ok := guard.Tag(q.Rows[i].Title + " " + q.Rows[i].Line)
	if !ok {
		return nil
	}
	st := guard.Store{Dir: filepath.Join(home, "state", "guard")}
	a, err := st.Allow(gid, guard.Host(), guard.AllowFor, now)
	if err != nil {
		return fmt.Errorf("answer saved, but the guard allow was not written: %w", err)
	}
	fmt.Fprintf(out, "allowed once for %d min on %s: %s\n", int(guard.AllowFor/time.Minute), a.Host, a.Command)
	return nil
}
