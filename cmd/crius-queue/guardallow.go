package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/guard"
	"github.com/orzazade/crius/internal/ownerqueue"
)

// answerGuarded acts on the owner's answer to a guard card (a NEED-OWNER line tagged [guard gID], posted by crius-hook
// when it refused a destructive command): "Allow once" writes the one-time allow, any answer closes the ask (so the
// next refusal asks again), and the T3 thread that asked is told. An answer not by the owner, or to another card, does
// nothing. stdout stays the one "[queue qN]" line the inbox pane sends on; the rest goes to errOut. A failure is an
// error: the asking session waits on it.
func answerGuarded(errOut io.Writer, home string, now time.Time, id, text, by string) error {
	if by != "owner" {
		return nil
	}
	q, err := ownerqueue.List(home, now)
	if err != nil {
		return fmt.Errorf("answer saved, but the guard card was not acted on: %w", err)
	}
	i := slices.IndexFunc(q.Rows, func(r ownerqueue.Row) bool { return r.ID == id })
	if i < 0 {
		return fmt.Errorf("answer saved, but row %s is gone: guard card not acted on", id)
	}
	gid, ok := guard.Tag(q.Rows[i].Title + " " + q.Rows[i].Line)
	if !ok {
		return nil
	}
	st := guard.Store{Dir: filepath.Join(home, "state", "guard")}
	a, err := st.Answer(gid, text, guard.Host(), guard.AllowFor, now)
	if err != nil {
		return fmt.Errorf("answer saved, but the guard card was not acted on: %w", err)
	}
	allowed := strings.EqualFold(strings.TrimSpace(text), guard.AllowAnswer)
	msg := fmt.Sprintf("[guard %s] The owner refused `%s`. Do not run it; carry on without it.", gid, a.Command)
	if allowed {
		fmt.Fprintf(errOut, "guard %s: allowed once for %d min on %s\n", gid, int(guard.AllowFor/time.Minute), a.Host)
		msg = fmt.Sprintf("[guard %s] The owner allowed `%s` once: run the exact same command again now (within %d minutes).",
			gid, a.Command, int(guard.AllowFor/time.Minute))
	}
	if a.Thread == "" {
		return nil // not a T3 thread: the session reads the answer from the bus
	}
	t3 := os.Getenv("T3CODE_CLI_PATH")
	if t3 == "" {
		t3 = "t3"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, t3, "thread", "send", a.Thread, msg).CombinedOutput(); err != nil {
		return fmt.Errorf("guard %s answered, but thread %s was not told (%v: %s); send it: %s thread send %s %q",
			gid, a.Thread, err, strings.TrimSpace(string(out)), t3, a.Thread, msg)
	}
	fmt.Fprintf(errOut, "guard %s: told thread %s\n", gid, a.Thread)
	return nil
}
