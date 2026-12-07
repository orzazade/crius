package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/guard"
	"github.com/orzazade/crius/internal/store"
)

// guardOn is the switch file: the guard refuses nothing until it exists, so it goes on only together with the owner's
// "Allow once" path (crius-queue answer), and Crius checks it before it is switched on for every team.
func guardOn(crius string) (bool, error) {
	_, err := os.Stat(filepath.Join(crius, "state", "guard.on"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// denyDestructive refuses a Bash command that matches a guarded rule (package guard) unless the owner allowed that exact
// command in this session once; a new refusal posts a NEED-OWNER card to crius:lead. Only T3 threads are guarded
// (T3CODE_THREAD_ID set, bypassPermissions mode), and only where the session's project settings make Claude Code drop
// the ask rules (guard.AsksLost on CLAUDE_PROJECT_DIR; none set counts as lost): the answer is sent to that thread,
// and elsewhere Claude Code's own ask (T3's approval) is the one tap. The allowed call gets an explicit allow, so Claude Code does not ask a second time. It
// returns whether it refused.
func denyDestructive(raw []byte, session, tool, cwd string, now time.Time) (bool, error) {
	if tool != "Bash" {
		return false, nil
	}
	var in struct {
		Mode  string `json:"permission_mode"`
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return false, fmt.Errorf("guard: PreToolUse Bash tool_input: %w", err)
	}
	thread := os.Getenv("T3CODE_THREAD_ID")
	if in.Mode != "bypassPermissions" || thread == "" {
		return false, nil
	}
	crius := store.Home()
	if on, err := guardOn(crius); !on {
		return false, err
	}
	// The project folder is where the session started; the call's cwd moves with cd, so it never decides.
	var errs []error
	if lost, err := guard.AsksLost(os.Getenv("CLAUDE_PROJECT_DIR")); err != nil {
		errs = append(errs, fmt.Errorf("guard: project settings not read, guarded: %w", err))
	} else if !lost {
		return false, nil // the ask rules hold here: T3's own approval asks the owner
	}
	home, _ := os.UserHomeDir()
	rules, err := guard.LoadRules(guard.SettingsFiles(home, os.Getenv("CLAUDE_CONFIG_DIR")))
	if err != nil {
		return false, errors.Join(append(errs, fmt.Errorf("guard: rules not read, nothing guarded: %w", err))...)
	}
	rule, hit, err := guard.Match(rules, in.Input.Command)
	if err != nil || !hit {
		return false, errors.Join(append(errs, err)...)
	}
	st := guard.Store{Dir: filepath.Join(crius, "state", "guard"), RowClosed: rowClosed(crius)}
	if ok, err := st.Consume(session, in.Input.Command, now); err != nil {
		errs = append(errs, fmt.Errorf("guard: allow not read, refused: %w", err)) // never let through on an error
	} else if ok {
		return false, errors.Join(append(errs, decide("allow", "allowed once by the owner (crius-guard)"))...)
	}
	a, fresh, err := st.Ask(guard.Ask{Session: session, Thread: thread, Command: in.Input.Command,
		Host: guard.Host(), Cwd: cwd, Rule: rule.Pattern}, now)
	card := "a card is"
	if err != nil {
		errs = append(errs, fmt.Errorf("guard: ask not saved: %w", err))
		card = "no card could be"
	} else if fresh {
		if err := postAsk(crius, a, now); err != nil {
			errs = append(errs, fmt.Errorf("guard: ask %s not posted: %w", a.ID, err), st.Drop(a))
			card = "no card could be"
		}
	}
	reason := fmt.Sprintf("refused by crius-guard: this matches the owner's ask-first rule `%s` (a destructive command). "+
		"It needs the owner's yes: %s posted to the owner inbox ([guard %s]). The answer is sent to this thread; when "+
		"the owner allows it, run the exact same command again within %d minutes. A changed command needs a new yes. "+
		"Do not work around this refusal.", rule.Pattern, card, a.ID, int(guard.AllowFor/time.Minute))
	return true, errors.Join(append(errs, decide("deny", reason))...)
}

// decide prints Claude Code's PreToolUse decision.
func decide(decision, reason string) error {
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": decision, "permissionDecisionReason": reason}})
	if err == nil {
		_, err = os.Stdout.Write(out)
	}
	return err
}

// rowClosed reports whether the owner inbox row of guard card id exists and is no longer open: answered in chat, or
// settled by Crius, without crius-queue answer closing the ask. A row not synced yet counts as open.
func rowClosed(crius string) func(string) bool {
	return func(id string) bool {
		raw, err := os.ReadFile(filepath.Join(crius, "state", "owner-queue.jsonl"))
		if err != nil {
			return false
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if !strings.Contains(l, "[guard "+id+"]") {
				continue
			}
			var r struct {
				State string `json:"state"`
			}
			if json.Unmarshal([]byte(l), &r) == nil && r.State != "" && r.State != "open" {
				return true
			}
		}
		return false
	}
}

// askText is the NEED-OWNER text for an ask, cut to fit the bus: the folder name first, then the command.
func askText(a guard.Ask) string {
	cut := func(s string, n int) string {
		if r := []rune(s); len(r) > n {
			return string(r[:max(n-1, 0)]) + "…"
		}
		return s
	}
	sess := a.Session
	if len(sess) > 8 {
		sess = sess[:8]
	}
	build := func(cmd string) string {
		return fmt.Sprintf("[guard %s] Allow once on %s: `%s` (session %s, in %s)? why: matches ask-first rule `%s`. options: %s | Refuse",
			a.ID, cut(a.Host, 24), cmd, sess, cut(filepath.Base(a.Cwd), 30), cut(a.Rule, 40), guard.AllowAnswer)
	}
	cmd := strings.Join(strings.Fields(a.Command), " ")
	room := store.MaxLen - len([]rune(build("")))
	return build(cut(cmd, room))
}

// postAsk puts the ask on crius.log as a NEED-OWNER line, which the owner inbox turns into a card with two options.
func postAsk(crius string, a guard.Ask, now time.Time) error {
	line, err := store.FormatLine("NEED-OWNER", "crius", "guard", askText(a), "crius:lead", now)
	if err != nil {
		return err
	}
	return store.AppendLine(crius, "crius", line)
}
