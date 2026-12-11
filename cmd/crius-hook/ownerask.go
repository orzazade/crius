package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/ownerask"
	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/store"
	"github.com/orzazade/crius/internal/watchdog"
)

// A question to the owner must stand alone (docs/RULES.md §4): he joins only when asked and did not follow the work. A
// written rule did not change the asks (owner 12-12: "telling quote wont fix it"), so two places refuse one that fails
// ownerask: a turn that ends on ❓ (checkStop) and an AskUserQuestion call (denyUnclearAsk).

const askRule = "a question to the owner must stand alone for someone who did not follow the work (docs/RULES.md §4)"

// checkStop gives the text that sends a turn back when its last reply ends on ❓ (the owner is needed, RULES §3.5) with a
// question that, and every .md file it names, fails ownerask; "" lets it stop. The second stop of the same turn
// (stop_hook_active) is always let through, so a session cannot loop: one ALERT on its project's bus names it instead.
// The reply is the input's last_assistant_message, or the transcript's last reply when the input has none.
func checkStop(raw []byte, in sessionstate.Input, at time.Time) (string, error) {
	var s struct {
		Reply      string `json:"last_assistant_message"`
		Active     bool   `json:"stop_hook_active"`
		Transcript string `json:"transcript_path"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("Stop input: %w", err)
	}
	reply := s.Reply
	if reply == "" && s.Transcript != "" {
		var err error
		if reply, err = lastReply(s.Transcript); err != nil {
			return "", fmt.Errorf("Stop %s: the reply was not checked: %w", in.SessionID, err)
		}
	}
	if ownerqueue.Status(reply) != "❓" || !strings.Contains(lastLine(reply), "❓") {
		return "", nil // a turn that ends on ❓ has it on its last line; one only named in the text asks nothing (12-12)
	}
	home := store.Home()
	ps := ownerask.CheckWithFile(reply, []string{in.Cwd, home, filepath.Join(home, "state")})
	if ps == nil {
		return "", nil
	}
	if !s.Active {
		return "Your turn ends on ❓, but " + askRule + ". Rewrite the question with these parts, in plain words, or " +
			"put it in a .md file and name its path:\n" + ownerask.Say(ps), nil
	}
	return "", alertUnclear(home, in, ps, at)
}

// alertUnclear posts one ALERT naming a session that stopped on an unclear question after one rewrite, on its project's
// bus when this machine has that bus live, else on Crius's.
func alertUnclear(home string, in sessionstate.Input, ps []ownerask.Problem, at time.Time) error {
	who, log := "", "crius"
	if st, err := sessionstate.Read(filepath.Join(home, "sessions"), in.SessionID); err == nil && st.Project != "" {
		who = st.Project + ":" + st.Role + ", "
		p := filepath.Join(home, "bus", st.Project+".log")
		if _, err := os.Stat(p); err == nil {
			if _, copied, err := store.RemoteCopy(p); err == nil && !copied {
				log = st.Project
			}
		}
	}
	text := fmt.Sprintf("session %s (%s%s) ended its turn on ❓ with a question the owner cannot read alone, after one "+
		"rewrite (RULES §4); first gap: %s", in.SessionID, who, in.Cwd, ps[0])
	return watchdog.PostOn(home, log, "ALERT", "crius:hook", "crius:lead", at, text)
}

// lastLine gives the last line of s that holds more than spaces.
func lastLine(s string) string {
	ls := strings.Split(strings.TrimRight(s, " \t\r\n"), "\n")
	return ls[len(ls)-1]
}

// tailMax is how much of a transcript's end lastReply reads: the last reply is near the end.
const tailMax = 4 << 20

// lastReply gives the text of the last assistant message with text in a Claude Code transcript, "" when a prompt of the
// owner's comes after every one.
func lastReply(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if st.Size() > tailMax {
		if _, err := f.Seek(st.Size()-tailMax, io.SeekStart); err != nil {
			return "", err
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var r struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(lines[i], &r) != nil {
			continue // a blank line, or one cut by the tail
		}
		var prompt string
		if r.Type == "user" && json.Unmarshal(r.Message.Content, &prompt) == nil {
			return "", nil // the owner's prompt: no reply after it
		}
		if r.Type != "assistant" {
			continue
		}
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		var text []string
		for _, bl := range blocks {
			if bl.Type == "text" {
				text = append(text, bl.Text)
			}
		}
		if len(text) > 0 {
			return strings.Join(text, "\n"), nil
		}
	}
	return "", nil
}

// denyUnclearAsk prints Claude Code's PreToolUse deny for an AskUserQuestion whose questions fail ownerask.CheckAsk, and
// returns whether it did.
func denyUnclearAsk(raw []byte) (bool, error) {
	var in struct {
		Input struct {
			Questions []ownerask.Question `json:"questions"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return false, fmt.Errorf("PreToolUse AskUserQuestion tool_input: %w", err)
	}
	ps := ownerask.CheckAsk(in.Input.Questions)
	if ps == nil {
		return false, nil
	}
	out, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": "PreToolUse", "permissionDecision": "deny",
		"permissionDecisionReason": "refused: " + askRule + ". Ask again with:\n" + ownerask.Say(ps)}})
	if err != nil {
		return false, err
	}
	_, err = os.Stdout.Write(out)
	return true, err
}
