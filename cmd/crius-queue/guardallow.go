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
// nothing. stdout stays the one "[queue qN]" line the inbox pane sends on, and the exit stays 0 once the answer is
// saved (the pane would show "Not sent" and a retry would fail as already answered): a guard step that fails is
// printed on errOut as GUARD NOT DONE with the command to finish it by hand.
func answerGuarded(errOut io.Writer, home string, now time.Time, id, text, by string) error {
	if err := actOnGuardCard(errOut, home, now, id, text, by); err != nil {
		fmt.Fprintln(errOut, "GUARD NOT DONE:", err)
	}
	return nil
}

func actOnGuardCard(errOut io.Writer, home string, now time.Time, id, text, by string) error {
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
	msg := fmt.Sprintf("[guard %s] The owner answered %q, not an allow, for `%s`. Do not run it; carry on without it.", gid, strings.TrimSpace(text), a.Command)
	if allowed {
		fmt.Fprintf(errOut, "guard %s: allowed once for %d min on %s\n", gid, int(guard.AllowFor/time.Minute), a.Host)
		msg = fmt.Sprintf("[guard %s] The owner allowed `%s` once: run the exact same command again now (within %d minutes).",
			gid, a.Command, int(guard.AllowFor/time.Minute))
	}
	if a.Thread == "" {
		return nil // not a T3 thread: the session reads the answer from the bus
	}
	t3 := t3Path()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second) // the inbox pane stops crius-queue after 10 s
	defer cancel()
	if out, err := exec.CommandContext(ctx, t3, "thread", "send", a.Thread, msg).CombinedOutput(); err != nil {
		return fmt.Errorf("guard %s answered, but thread %s was not told (%v: %s); send it: %s thread send %s %q",
			gid, a.Thread, err, strings.TrimSpace(string(out)), t3, a.Thread, msg)
	}
	fmt.Fprintf(errOut, "guard %s: told thread %s\n", gid, a.Thread)
	return nil
}

// t3Path is the T3 CLI: $T3CODE_CLI_PATH, else the app's own ~/.t3/bin/t3 (the npm copy on PATH can be older), else t3.
func t3Path() string {
	if p := os.Getenv("T3CODE_CLI_PATH"); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		if p := filepath.Join(home, ".t3", "bin", "t3"); fileExists(p) {
			return p
		}
	}
	return "t3"
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
