package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/guard"
	"github.com/orzazade/crius/internal/testutil"
)

func bashCall(t *testing.T, session, command string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": session, "hook_event_name": "PreToolUse", "cwd": "/w/repo",
		"tool_name": "Bash", "tool_input": map[string]string{"command": command}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// guardWorld is a hook world whose personal settings ask before `git branch -D *` and before a prod command, with the
// guard switched on.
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
	if err := json.Unmarshal([]byte(out), &v); err != nil || v.H.Decision != "deny" {
		t.Fatalf("hook stdout is not a deny: %q (%v)", out, err)
	}
	return v.H.Reason
}

// G1 red tests: a guarded command is refused without an allow, and the refusal posts one card to crius:lead.
func TestGuardRefusesADestructiveCommandAndAsksTheOwnerOnce(t *testing.T) {
	w := guardWorld(t)
	reason := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", "git -C /w/repo branch -D old")))
	id := guard.ID("sess-1", "git -C /w/repo branch -D old")
	if !strings.Contains(reason, "[guard "+id+"]") || !strings.Contains(reason, "git branch -D *") {
		t.Fatalf("reason does not name the card and the rule: %q", reason)
	}
	hookOut(t, w.env(), bashCall(t, "sess-1", "git -C /w/repo branch -D old")) // the session tries again
	bus, err := os.ReadFile(filepath.Join(w.crius, "bus", "crius.log"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(bus), "NEED-OWNER crius:guard -> crius:lead"); n != 1 ||
		!strings.Contains(string(bus), "[guard "+id+"] Allow once on "+guard.Host()) || !strings.Contains(string(bus), "options: Allow once | Refuse") {
		t.Fatalf("want one guard card on crius.log, got %d:\n%s", n, bus)
	}
}

// With the owner's allow, that exact command in that session passes once; a different command or session, and the
// same command a second time, are refused.
func TestGuardAllowPassesExactlyOnce(t *testing.T) {
	w := guardWorld(t)
	cmd := "git branch -D old"
	deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd)))
	st := guard.Store{Dir: filepath.Join(w.crius, "state", "guard")}
	if _, err := st.Allow(guard.ID("sess-1", cmd), guard.Host(), guard.AllowFor, time.Now()); err != nil {
		t.Fatal(err)
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-2", cmd))); r == "" {
		t.Fatal("another session used the allow")
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd+" other"))); r == "" {
		t.Fatal("another command used the allow")
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd))); r != "" {
		t.Fatalf("the allowed command was refused: %q", r)
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd))); r == "" {
		t.Fatal("the allow was used twice")
	}
}

// An expired allow does not let the command through.
func TestGuardExpiredAllowRefused(t *testing.T) {
	w := guardWorld(t)
	cmd := "git branch -D old"
	deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd)))
	st := guard.Store{Dir: filepath.Join(w.crius, "state", "guard")}
	if _, err := st.Allow(guard.ID("sess-1", cmd), guard.Host(), guard.AllowFor, time.Now().Add(-guard.AllowFor-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", cmd))); r == "" {
		t.Fatal("an expired allow let the command through")
	}
}

// Off by default, prod entries are not this guard's, and harmless commands pass.
func TestGuardLetsThroughWhenOffProdOrHarmless(t *testing.T) {
	w := guardWorld(t)
	for _, c := range []string{"git branch -d old", "kubectl get pods -n prod", "git status"} {
		if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", c))); r != "" {
			t.Fatalf("%q refused: %q", c, r)
		}
	}
	if err := os.Remove(filepath.Join(w.crius, "state", "guard.on")); err != nil {
		t.Fatal(err)
	}
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", "git branch -D old"))); r != "" {
		t.Fatalf("guard off, still refused: %q", r)
	}
}

// An allow that cannot be read (here the allow folder is a file) refuses: a destructive command is never let through
// on an error.
func TestGuardRefusesWhenTheAllowCannotBeRead(t *testing.T) {
	w := guardWorld(t)
	testutil.Write(t, filepath.Join(w.crius, "state", "guard", "allow"), "not a folder")
	if r := deniedFor(t, hookOut(t, w.env(), bashCall(t, "sess-1", "git branch -D old"))); r == "" {
		t.Fatal("an unreadable allow let the command through")
	}
}
