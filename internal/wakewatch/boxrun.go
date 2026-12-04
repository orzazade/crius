package wakewatch

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A run that dies on a box must wake Crius, whatever killed it (night 12-04). Two deaths went unseen that day:
//   - Quotes · item 7, a T3 thread on the Legion, failed at 03:00 on "Killed: out of memory." and sat 8.5 h. The sweep read
//     only the Mac's T3 store, and skipped a failed run whose error no carry-on cures with no word.
//   - the ThinkPad AXI lead (tmux axi:lead) died on "API Error: Connection lost mid-response" at 17:51 and sat 24 h. Its
//     screen did not read as a stop; what the screen showed then was not kept.
//
// So the sweep reads every box's T3 store (FailedThread.Env), and says each failed run once (deadRun). For a remote tab it
// reads the session's own transcript and session file on the box (ReadSession), which no screen layout hides: a last turn
// that died on an API Error, idle boxStallAfter, wakes Crius once.

const (
	boxStallAfter = 10 * time.Minute // a tab whose last turn died on an API Error, idle this long, wakes Crius
	failedFresh   = 24 * time.Hour   // a failed run older than this when first seen was left so before this check
)

// accountFailure says a run failed because its account cannot run (a usage limit, a sign-in the owner must renew, an unpaid
// subscription): every thread on that account fails at once, and the quota, sign-in and ACCOUNT-DOWN checks say it once
// per account, so the run itself is not said (TestProviderErrorsLeavesOtherFailures).
func accountFailure(th FailedThread) bool {
	return th.Class == "usage_limit" || notCuredRe.MatchString(th.Message) || billingRe.MatchString(th.Message) ||
		strings.Contains(th.Message, "could not authenticate")
}

// deadRun gives the ALERT text for one failed T3 run, once: a run no carry-on cures, or one on another machine, which
// the Mac's t3 cannot send a carry-on to. The key holds the run, so a new run that fails again is a new wake, and a fixed
// thread says nothing. "" when there is nothing to say.
func deadRun(d ProviderDeps, st *providerState, rep *ProviderReport, th FailedThread, at time.Time) string {
	if d.Now.Sub(at) > failedFresh || accountFailure(th) {
		return ""
	}
	key := "dead " + th.Env + " " + th.ID + " " + th.Run
	rep.Stopped++
	if _, seen := st.Stops[key]; seen {
		return ""
	}
	st.Stops[key] = providerStop{d.Now, "alerted"}
	env := envName(th.Env)
	why := strings.TrimSpace(th.Class + ": " + strings.Join(strings.Fields(th.Message), " "))
	if th.Class == "" && th.Message == "" {
		why = "no error item"
	}
	if r := []rune(why); len(r) > 160 {
		why = string(r[:160]) + "…"
	}
	return fmt.Sprintf("T3 thread %q (%s, %s) on %s: its run %s at %s (%s); nothing restarts it: look at it",
		th.Title, th.Project, th.ID, env, th.Status, at.Local().Format("2006-01-02 15:04"), why)
}

// EnvError is a T3 store that could not be read, by the machine it is on ("" the Mac): ProviderDeps.Threads joins one per
// store it could not read, and the sweep says each as its own failed look.
type EnvError struct {
	Env string
	Err error
}

func (e EnvError) Error() string { return envName(e.Env) + ": " + e.Err.Error() }
func (e EnvError) Unwrap() error { return e.Err }

// envName names a machine for a line: "the Mac" for "".
func envName(env string) string {
	if env == "" {
		return "the Mac"
	}
	return env
}

// SessionLook is what ReadSession read of a Claude Code session on a box: its id, its transcript, its status in the
// session file ("idle", "busy"; "" when the file has none), and whether its last turn died on an API Error (Line, At).
type SessionLook struct {
	Session, Path, Status string
	Stopped               bool
	Line                  string
	At                    time.Time
}

// ReadSession reads a tab's session as ProviderDeps.Session gives it: the session file's JSON on one line, the
// transcript's path, then the transcript's last lines. "" is no session to read. The newest turn entry (a user or
// assistant message of the main chain; a compaction's summary and meta lines are none) decides: an assistant message
// that is an API error ("API Error", not "Retrying") with the session idle is a stop. A line it cannot read is an error,
// never "no stop".
func ReadSession(answer string) (SessionLook, error) {
	var look SessionLook
	if strings.TrimSpace(answer) == "" {
		return look, nil
	}
	lines := strings.Split(strings.TrimRight(answer, "\n"), "\n")
	if len(lines) < 2 {
		return look, fmt.Errorf("session answer cut short: %.200q", answer)
	}
	var file struct {
		SessionID string `json:"sessionId"`
		Status    string `json:"status"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &file); err != nil || file.SessionID == "" {
		return look, fmt.Errorf("session file: %v: %.200q", err, lines[0])
	}
	look.Session, look.Status, look.Path = file.SessionID, file.Status, strings.TrimSpace(lines[1])
	for i := len(lines) - 1; i >= 2; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		var e struct {
			Type              string
			IsSidechain       bool
			IsMeta            bool
			IsCompactSummary  bool
			IsAPIErrorMessage bool `json:"isApiErrorMessage"`
			Timestamp         time.Time
			Message           struct{ Content json.RawMessage }
		}
		if err := json.Unmarshal([]byte(lines[i]), &e); err != nil {
			return look, fmt.Errorf("%s line %d from the end: %v", look.Path, len(lines)-i, err)
		}
		if e.Type != "user" && e.Type != "assistant" || e.IsSidechain || e.IsMeta || e.IsCompactSummary {
			continue
		}
		if e.Type != "assistant" || !e.IsAPIErrorMessage {
			return look, nil
		}
		text := contentText(e.Message.Content)
		if !strings.Contains(text, "API Error") || strings.Contains(text, "Retrying") || notCuredRe.MatchString(text) || billingRe.MatchString(text) || look.Status != "" && look.Status != "idle" {
			return look, nil
		}
		look.Stopped, look.Line, look.At = true, strings.Join(strings.Fields(text), " "), e.Timestamp
		return look, nil
	}
	return look, nil
}

// toldOfTab says the screen check already told Crius of a stop of tab t since at: it alerted that the tab stopped again
// after a restart, or that its restart could not be sent. The session check then does not say the same death again.
func toldOfTab(st *providerState, t RemoteTab, at time.Time) bool {
	for k, s := range st.Stops {
		if strings.HasPrefix(k, "tab "+t.String()+" ") && s.Did != "restarted" && !s.At.Before(at) {
			return true
		}
	}
	return false
}

// statusName names a session file's status for a dry run: "status idle", or "no status" when the file has none.
func statusName(s string) string {
	if s == "" {
		return "no status"
	}
	return "status " + s
}

// contentText is a message's text: a plain string, or the text parts of a list.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		if p.Type == "text" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, " ")
}

// idleCompactRe is the line Claude Code prints when it compacts an idle session before the prompt cache expires; above
// it, under the last turn's "✻ … done" line, it lists what it restored ("⎿  Read …", "⎿  Skills restored …").
var idleCompactRe = regexp.MustCompile(`^\s*[●⏺]\s*Compacted while idle\b`)

// dropIdleCompaction takes an idle compaction's lines out of a screen's body lines: the "Compacted while idle" line and
// the restored-file lines between it and the "✻ … done" line above, so the turn before it is the last one read. Lines
// that are anything else there (a new turn) leave the body as it is.
func dropIdleCompaction(lines []string) []string {
	c := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if idleCompactRe.MatchString(lines[i]) {
			c = i
			break
		}
	}
	if c < 0 {
		return lines
	}
	for _, l := range lines[c+1:] { // a reply or a prompt after it is a new turn; a right-aligned notice is none
		if l = strings.TrimSpace(l); replyRe.MatchString(l) || strings.HasPrefix(l, ">") || strings.HasPrefix(l, "❯") {
			return lines
		}
	}
	k := c - 1
	for ; k >= 0; k-- {
		l := strings.TrimSpace(lines[k])
		if strings.HasPrefix(l, "✻") {
			break
		}
		if l != "" && !strings.HasPrefix(l, "⎿") {
			return lines
		}
	}
	if k < 0 {
		return lines
	}
	return append(append([]string{}, lines[:k+1]...), lines[c+1:]...)
}
