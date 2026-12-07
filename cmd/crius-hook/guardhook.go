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
// command in this session once; a new refusal posts a NEED-OWNER card to crius:lead. It returns whether it refused.
func denyDestructive(raw []byte, session, tool, cwd string, now time.Time) (bool, error) {
	if tool != "Bash" {
		return false, nil
	}
	crius := store.Home()
	if on, err := guardOn(crius); !on {
		return false, err
	}
	var in struct {
		Input struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return false, fmt.Errorf("guard: PreToolUse Bash tool_input: %w", err)
	}
	home, _ := os.UserHomeDir()
	rules, err := guard.LoadRules(guard.SettingsFiles(home, os.Getenv("CLAUDE_CONFIG_DIR")))
	if err != nil {
		return false, fmt.Errorf("guard: rules not read, nothing guarded: %w", err)
	}
	rule, hit, err := guard.Match(rules, in.Input.Command)
	if err != nil || !hit {
		return false, err
	}
	st := guard.Store{Dir: filepath.Join(crius, "state", "guard")}
	var errs []error
	if ok, err := st.Consume(session, in.Input.Command, now); err != nil {
		errs = append(errs, fmt.Errorf("guard: allow not read, refused: %w", err)) // never let through on an error
	} else if ok {
		return false, nil
	}
	a, fresh, err := st.Ask(guard.Ask{Session: session, Command: in.Input.Command, Host: guard.Host(), Cwd: cwd, Rule: rule.Pattern}, now)
	if err != nil {
		errs = append(errs, fmt.Errorf("guard: ask not saved: %w", err))
	} else if fresh {
		if err := postAsk(crius, a, now); err != nil {
			errs = append(errs, fmt.Errorf("guard: ask %s not posted: %w", a.ID, err))
		}
	}
	reason := fmt.Sprintf("refused by crius-guard: this matches the owner's ask-first rule `%s` (a destructive command). "+
		"The owner must allow it: card [guard %s] is in the owner inbox (crius:lead). Wait for the answer; when the owner "+
		"allows it, run the exact same command again in this session within %d minutes. A changed command needs a new "+
		"yes. Do not work around this refusal.", rule.Pattern, a.ID, int(guard.AllowFor/time.Minute))
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}})
	if err == nil {
		_, err = os.Stdout.Write(out)
	}
	return true, errors.Join(append(errs, err)...)
}

// postAsk puts the ask on crius.log as a NEED-OWNER line, which the owner inbox turns into a card with two options.
func postAsk(crius string, a guard.Ask, now time.Time) error {
	cmd := strings.Join(strings.Fields(a.Command), " ")
	if r := []rune(cmd); len(r) > 100 {
		cmd = string(r[:100]) + "…"
	}
	sess := a.Session
	if len(sess) > 8 {
		sess = sess[:8]
	}
	text := fmt.Sprintf("[guard %s] Allow once on %s: `%s` (session %s, in %s)? why: matches ask-first rule `%s`. options: %s | Refuse",
		a.ID, a.Host, cmd, sess, filepath.Base(a.Cwd), a.Rule, guard.AllowAnswer)
	line, err := store.FormatLine("NEED-OWNER", "crius", "guard", text, "crius:lead", now)
	if err != nil {
		return err
	}
	return store.AppendLine(crius, "crius", line)
}
