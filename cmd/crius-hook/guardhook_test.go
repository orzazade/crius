package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/orzazade/crius/internal/guard"
	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/testutil"
)

func bashIn(t *testing.T, mode, session, cwd, command string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": session, "hook_event_name": "PreToolUse", "cwd": cwd,
		"permission_mode": mode, "tool_name": "Bash", "tool_input": map[string]string{"command": command}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// bashCall is a Bash call from a T3 thread (bypassPermissions).
func bashCall(t *testing.T, session, command string) string {
	return bashIn(t, "bypassPermissions", session, "/w/repo", command)
}

// guardWorld is a hook world whose personal settings ask before `git branch -D *` and before a prod command, with the
// guard switched on.
// tenv is the hook environment of a T3 thread.
func tenv(w world) []string { return append(w.env(), "T3CODE_THREAD_ID=mcp:t-1") }

func guardWorld(t *testing.T) world {
	w := newWorld(t)
	testutil.Write(t, filepath.Join(w.home, ".claude", "settings.json"),
		`{"permissions":{"ask":["Bash(git branch -D *)","Bash(kubectl *prod*)"]}}`)
	testutil.Write(t, filepath.Join(w.crius, "state", "guard.on"), "")
	if err := os.MkdirAll(filepath.Join(w.crius, "bus"), 0o700); err != nil {
		t.Fatal(err)
	}
	return w
}

func deniedFor(t *testing.T, out string) string {
	t.Helper()
	if out == "" {
		return ""
	}
	var v struct {
		H struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.H.Decision != "deny" && v.H.Decision != "allow" {
		t.Fatalf("hook stdout is not a decision: %q (%v)", out, err)
	}
	if v.H.Decision == "allow" {
		return ""
	}
	return v.H.Reason
}

// cards are the guard card ids on crius.log, oldest first.
func cards(t *testing.T, w world) []string {
	t.Helper()
	bus, err := os.ReadFile(filepath.Join(w.crius, "bus", "crius.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, l := range strings.Split(string(bus), "\n") {
		if id, ok := guard.Tag(l); ok && strings.Contains(l, "NEED-OWNER crius:guard -> crius:lead") {
			ids = append(ids, id)
		}
	}
	return ids
}

func answer(t *testing.T, w world, id, text string) {
	t.Helper()
	st := guard.Store{Dir: filepath.Join(w.crius, "state", "guard")}
	if _, err := st.Answer(id, text, guard.Host(), guard.AllowFor, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// G1 red tests: a guarded command is refused without an allow, and the refusal posts one card to crius:lead, which
// the owner inbox reads as a row with the two options.
func TestGuardRefusesADestructiveCommandAndAsksTheOwnerOnce(t *testing.T) {
	w := guardWorld(t)
	if err := ownerqueue.Init(w.crius, time.Now().Add(-time.Hour).Format("2006-01-02T15:04")); err != nil {
		t.Fatal(err)
	}
	reason := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git -C /w/repo branch -D old")))
	hookOut(t, tenv(w), bashCall(t, "sess-1", "git -C /w/repo branch -D old")) // the session tries again
	ids := cards(t, w)
	if len(ids) != 1 || !strings.Contains(reason, "[guard "+ids[0]+"]") || !strings.Contains(reason, "git branch -D *") {
		t.Fatalf("want one card named in the reason, got %v; reason %q", ids, reason)
	}
	q, err := ownerqueue.List(w.crius, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	open := q.OpenRows()
	if len(open) != 1 || strings.Join(open[0].Options, "|") != "Allow once|Refuse" {
		t.Fatalf("want one inbox row with Allow once | Refuse, got %+v", open)
	}
}

// With the owner's allow, that exact command in that session passes once; a different command or session, and the
// same command a second time, are refused.
func TestGuardAllowPassesExactlyOnce(t *testing.T) {
	w := guardWorld(t)
	cmd := "git branch -D old"
	deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)))
	answer(t, w, cards(t, w)[0], "Allow once")
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-2", cmd))); r == "" {
		t.Fatal("another session used the allow")
	}
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd+" other"))); r == "" {
		t.Fatal("another command used the allow")
	}
	// the allowed call gets an explicit allow, so Claude Code's own ask does not make the owner approve twice
	if out := hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)); !strings.Contains(out, `"permissionDecision":"allow"`) {
		t.Fatalf("the allowed command did not get an allow: %q", out)
	}
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd))); r == "" {
		t.Fatal("the allow was used twice")
	}
}

// Review P1-1: after the owner answered (allowed and used, or refused), the same command refused again posts a new
// card, so the owner can be asked again the same day.
func TestGuardAsksAgainAfterAnAnswer(t *testing.T) {
	for _, ans := range []string{"Allow once", "Refuse"} {
		w := guardWorld(t)
		cmd := "git branch -D old"
		deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)))
		answer(t, w, cards(t, w)[0], ans)
		hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)) // allowed: passes once; refused: refused
		r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)))
		ids := cards(t, w)
		if r == "" || len(ids) != 2 || ids[0] == ids[1] || !strings.Contains(r, ids[1]) {
			t.Fatalf("after %q: want a second, new card named in the refusal; cards %v, reason %q", ans, ids, r)
		}
	}
}

// Review P1-2: a long folder, host and command still give a card within the bus limit.
func TestGuardCardFitsTheBusWithALongFolder(t *testing.T) {
	w := guardWorld(t)
	cmd := "git branch -D " + strings.Repeat("feature-81364-upgrade-svc-quote-to-net10-", 6)
	in := bashIn(t, "bypassPermissions", "sess-1", "/w/feature-81364-upgrade-svc-quote-to-net10-and-more-words-here", cmd)
	deniedFor(t, hookOut(t, tenv(w), in))
	bus, _ := os.ReadFile(filepath.Join(w.crius, "bus", "crius.log"))
	if len(cards(t, w)) != 1 {
		t.Fatalf("no card posted for a long folder; log %s", logText(t, w))
	}
	_, text, _ := strings.Cut(strings.TrimSpace(string(bus)), "— ")
	if n := utf8.RuneCountInString(text); n > 300 {
		t.Fatalf("card text is %d chars", n)
	}
}

// A card that could not be posted (no bus folder) leaves no ask behind: the next refusal posts it.
func TestGuardPostFailureAsksAgain(t *testing.T) {
	w := guardWorld(t)
	if err := os.Remove(filepath.Join(w.crius, "bus")); err != nil {
		t.Fatal(err)
	}
	r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old")))
	if !strings.Contains(r, "no card could be posted") {
		t.Fatalf("reason does not say the card failed: %q", r)
	}
	if err := os.MkdirAll(filepath.Join(w.crius, "bus"), 0o700); err != nil {
		t.Fatal(err)
	}
	deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old")))
	if n := len(cards(t, w)); n != 1 {
		t.Fatalf("after the bus came back, want 1 card, got %d", n)
	}
}

// An expired allow does not let the command through.
func TestGuardExpiredAllowRefused(t *testing.T) {
	w := guardWorld(t)
	cmd := "git branch -D old"
	deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd)))
	st := guard.Store{Dir: filepath.Join(w.crius, "state", "guard")}
	if _, err := st.Answer(cards(t, w)[0], "Allow once", guard.Host(), guard.AllowFor, time.Now().Add(-guard.AllowFor-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", cmd))); r == "" {
		t.Fatal("an expired allow let the command through")
	}
}

// Off by default, prod entries are not this guard's, harmless commands pass, and a terminal session (not
// bypassPermissions) keeps Claude Code's own ask prompt.
func TestGuardLetsThroughWhenOffProdHarmlessOrTerminal(t *testing.T) {
	w := guardWorld(t)
	for _, c := range []string{"git branch -d old", "kubectl get pods -n prod", "git status"} {
		if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", c))); r != "" {
			t.Fatalf("%q refused: %q", c, r)
		}
	}
	for _, mode := range []string{"default", "acceptEdits", "auto", ""} {
		if r := deniedFor(t, hookOut(t, tenv(w), bashIn(t, mode, "sess-1", "/w/repo", "git branch -D old"))); r != "" {
			t.Fatalf("mode %q refused: %q", mode, r)
		}
	}
	// review 2 P1: a cmux session Crius launched in bypassPermissions is no T3 thread: no answer could reach it
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", "git branch -D old"))); r != "" {
		t.Fatalf("a session with no T3 thread was refused: %q", r)
	}
	if err := os.Remove(filepath.Join(w.crius, "state", "guard.on")); err != nil {
		t.Fatal(err)
	}
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old"))); r != "" {
		t.Fatalf("guard off, still refused: %q", r)
	}
}

// An allow that cannot be read (here the allow folder is a file) refuses: a destructive command is never let through
// on an error.
func TestGuardRefusesWhenTheAllowCannotBeRead(t *testing.T) {
	w := guardWorld(t)
	testutil.Write(t, filepath.Join(w.crius, "state", "guard", "allow"), "not a folder")
	if r := deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old"))); r == "" {
		t.Fatal("an unreadable allow let the command through")
	}
}

// Review 2 P2-1: a card answered outside crius-queue answer (in chat, or settled by Crius) closes the ask through its
// inbox row, so the next refusal posts a new card instead of waiting a day.
func TestGuardAsksAgainWhenTheInboxRowIsClosed(t *testing.T) {
	w := guardWorld(t)
	deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old")))
	id := cards(t, w)[0]
	testutil.Write(t, filepath.Join(w.crius, "state", "owner-queue.jsonl"),
		`{"id":"q1","title":"[guard `+id+`] Allow once on mac","from":"Crius","opened":"","state":"answered","answer":"Refuse"}`+"\n")
	deniedFor(t, hookOut(t, tenv(w), bashCall(t, "sess-1", "git branch -D old")))
	if ids := cards(t, w); len(ids) != 2 {
		t.Fatalf("want a new card after the row closed, got %v", ids)
	}
}
