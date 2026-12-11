package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/testutil"
)

// hookRun feeds one hook input to the binary and gives its exit code, stdout and stderr.
func hookRun(t *testing.T, env []string, stdin string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out.String(), errb.String()
	} else if err != nil {
		t.Fatal(err)
	}
	return 0, out.String(), errb.String()
}

func stopInput(t *testing.T, fields map[string]any) string {
	t.Helper()
	in := map[string]any{"session_id": "s-1", "hook_event_name": "Stop", "cwd": "/w/crius"}
	for k, v := range fields {
		in[k] = v
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func goodQuestion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "ownerask", "testdata", "good-question.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A real Quotes ask of 12-11 23:12, as a turn end on ❓.
const shortAsk = "Rows 54/56: Q5 sort by Quote ID: A newest first (pick), B oldest first. Q6 box: A keep (pick), B move.\n\n❓"

// A turn that ends on ❓ with a question the owner cannot read alone is sent back once with what to add (docs/RULES.md
// §4; owner 12-12: "telling quote wont fix it").
func TestAShortQuestionTurnEndIsSentBack(t *testing.T) {
	w := newWorld(t)
	rc, out, errs := hookRun(t, w.env(), stopInput(t, map[string]any{"last_assistant_message": shortAsk}))
	if rc != 2 || out != "" {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out, errs)
	}
	for _, part := range []string{"What it is about:", "What happened:", "Options:", "My pick:", "RULES.md §4"} {
		if !strings.Contains(errs, part) {
			t.Errorf("stderr does not name %q:\n%s", part, errs)
		}
	}
}

// Claude Code versions with no last_assistant_message in the Stop input: the reply is read from the transcript.
func TestTheReplyIsReadFromTheTranscriptWhenTheInputHasNone(t *testing.T) {
	w := newWorld(t)
	tr := filepath.Join(w.home, "t.jsonl")
	line := func(typ string, content any) string {
		b, _ := json.Marshal(map[string]any{"type": typ, "message": map[string]any{"role": typ, "content": content}})
		return string(b) + "\n"
	}
	testutil.Write(t, tr, line("user", "go")+
		line("assistant", []map[string]any{{"type": "text", "text": "Looking."}})+
		line("assistant", []map[string]any{{"type": "tool_use", "id": "x", "name": "Bash", "input": map[string]any{}}})+
		line("user", []map[string]any{{"type": "tool_result", "tool_use_id": "x", "content": "ok"}})+
		line("assistant", []map[string]any{{"type": "text", "text": shortAsk}}))
	if rc, _, errs := hookRun(t, w.env(), stopInput(t, map[string]any{"transcript_path": tr})); rc != 2 ||
		!strings.Contains(errs, "What it is about:") {
		t.Fatalf("rc=%d stderr=%q", rc, errs)
	}
}

// The second stop of the same turn (stop_hook_active) is let through, so a session can never loop; one ALERT on its
// project's bus names it.
func TestTheSecondTryStopsAndAlerts(t *testing.T) {
	w := newWorld(t)
	bus := filepath.Join(w.crius, "bus", "quotes.log")
	testutil.Write(t, bus, "")
	in := stopInput(t, map[string]any{"last_assistant_message": shortAsk, "stop_hook_active": true})
	if rc, out, errs := hookRun(t, w.env(), in); rc != 0 || out != "" {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out, errs)
	}
	b, err := os.ReadFile(bus)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 1 ||
		!strings.Contains(lines[0], " ALERT crius:hook -> crius:lead — ") || !strings.Contains(lines[0], "s-1") ||
		!strings.Contains(lines[0], "quotes:p1") {
		t.Fatalf("bus: %q", b)
	}
}

func TestAClearQuestionOrAnotherEndStops(t *testing.T) {
	w := newWorld(t)
	q := filepath.Join(w.home, "QUESTION.md")
	testutil.Write(t, q, goodQuestion(t))
	for name, reply := range map[string]string{
		"whole question":  goodQuestion(t) + "\n❓",
		"question file":   "Tell the backend team about stuck orders? The whole question is in " + q + ".\n\n❓",
		"done, not asked": "Rows 54/56 fixed.\n\n✅",
		"working":         "Build running.\n\n⏳",
		"no reply":        "",
	} {
		if rc, out, errs := hookRun(t, w.env(), stopInput(t, map[string]any{"last_assistant_message": reply})); rc != 0 ||
			out != "" || strings.Contains(errs, "What it is about") {
			t.Errorf("%s: rc=%d stdout=%q stderr=%q", name, rc, out, errs)
		}
	}
}

func askInput(t *testing.T, qs []map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"session_id": "s-1", "hook_event_name": "PreToolUse", "cwd": "/w/crius",
		"tool_name": "AskUserQuestion", "tool_input": map[string]any{"questions": qs}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAnUnclearAskUserQuestionIsDenied(t *testing.T) {
	w := newWorld(t)
	out := hookOut(t, w.env(), askInput(t, []map[string]any{{"question": "Q9: fix on J5 or wait?", "header": "Q9",
		"multiSelect": false, "options": []map[string]any{{"label": "Fix", "description": "1 commit"}, {"label": "Wait", "description": "J5"}}}}))
	if !json.Valid([]byte(out)) || !strings.Contains(out, `"permissionDecision":"deny"`) ||
		!strings.Contains(out, "30 words") || !strings.Contains(out, "(Recommended)") || !strings.Contains(out, "RULES.md §4") {
		t.Fatalf("stdout %q", out)
	}
}

func TestAClearAskUserQuestionPasses(t *testing.T) {
	w := newWorld(t)
	q := "Quotes, placing orders: on 11 Dec the QA tester found an order that hangs forever (her comment on ticket 1001, " +
		"screenshot qa-53-58/row53-img0.png). The cause is a small bug in the order backend's error handling. Should we " +
		"send them the drafted note qa-53-58/BACKEND-NOTE-DRAFT.md?"
	if out := hookOut(t, w.env(), askInput(t, []map[string]any{{"question": q, "header": "Stuck order", "multiSelect": false,
		"options": []map[string]any{
			{"label": "Send it (Recommended)", "description": "A future failed order shows as failed and can be retried; costs them minutes."},
			{"label": "Do not send", "description": "Nothing changes, and the next failed order hangs the same way again."},
		}}})); out != "" {
		t.Fatalf("stdout %q", out)
	}
}

// A reply that only mentions ❓ (a report about this check, 12-12) ends on its last line, not on that mention: it is
// not sent back. A ❓ on the last line still is.
func TestAReplyThatOnlyMentionsTheAskEmojiStops(t *testing.T) {
	w := newWorld(t)
	reply := "Live proof: the real Stop input (\"probe done ❓\") gave exit 2.\n\nAll three boxes are done."
	if rc, out, errs := hookRun(t, w.env(), stopInput(t, map[string]any{"last_assistant_message": reply})); rc != 0 || out != "" || errs != "" {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out, errs)
	}
	if rc, _, _ := hookRun(t, w.env(), stopInput(t, map[string]any{"last_assistant_message": "Q9: A or B? ❓"})); rc != 2 {
		t.Fatalf("a ❓ on the last line: rc=%d", rc)
	}
}
