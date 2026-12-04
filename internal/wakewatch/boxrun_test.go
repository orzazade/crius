package wakewatch_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/wakewatch"
)

// The 12-04 death of Quotes · item 7 on the Legion: run 3 failed at 03:00 +04 on "Killed: out of memory." (its error
// item, as the Legion's T3 store holds it). Nobody saw it for 8.5 h; the owner found it.
func item7(run string, ended time.Time) wakewatch.FailedThread {
	return wakewatch.FailedThread{ID: "mcp:launch:19c1997637339965e9a4cf9ca77f9d292be04c22ccad356055d85b59f4d0b33e",
		Title: "Quotes · item 7", Project: "Quotes", Run: run,
		Status: "failed", Ended: ended, Class: "transport_error", Message: "Killed: out of memory."}
}

func TestAFailedT3RunThatNoCarryOnCuresWakesCriusOncePerFailure(t *testing.T) {
	home := t.TempDir()
	ended := time.Date(2026, 12, 3, 23, 0, 15, 241e6, time.UTC)
	f := &fakeSweep{threads: []wakewatch.FailedThread{item7("run:3", ended)}}
	now := ended.Add(4 * time.Minute)
	if _, err := wakewatch.ProviderErrors(f.deps(home, now)); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 1 || !strings.HasPrefix(f.posts[0], "ALERT ") || len(f.crius) != 1 || len(f.sentThread) != 0 {
		t.Fatalf("want one ALERT and no restart; posts %q crius %q sent %q", f.posts, f.crius, f.sentThread)
	}
	for _, want := range []string{"Quotes · item 7", "Quotes", item7("", ended).ID, "transport_error",
		"Killed: out of memory.", ended.Local().Format("2006-01-02 15:04")} {
		if !strings.Contains(f.posts[0], want) {
			t.Errorf("alert %q does not name %q", f.posts[0], want)
		}
	}
	// the same failure read again: quiet
	if _, err := wakewatch.ProviderErrors(f.deps(home, now.Add(5*time.Minute))); err != nil || len(f.posts) != 1 {
		t.Fatalf("again: %v %q", err, f.posts)
	}
	// fixed (its next run ended well: no longer in the failed list), then a new run fails: a new state, one more wake
	f.threads = nil
	if _, err := wakewatch.ProviderErrors(f.deps(home, now.Add(10*time.Minute))); err != nil || len(f.posts) != 1 {
		t.Fatalf("fixed: %v %q", err, f.posts)
	}
	f.threads = []wakewatch.FailedThread{item7("run:5", ended.Add(2*time.Hour))}
	if _, err := wakewatch.ProviderErrors(f.deps(home, ended.Add(2*time.Hour+5*time.Minute))); err != nil || len(f.posts) != 2 ||
		!strings.Contains(f.posts[1], "Killed: out of memory.") {
		t.Fatalf("second failure: %v %q", err, f.posts)
	}
}

// An interrupted run was stopped by someone, and a failure older than a day was left so before this check: neither wakes.
func TestAnInterruptedOrDayOldFailedRunStaysQuiet(t *testing.T) {
	ended := time.Date(2026, 12, 3, 23, 0, 15, 0, time.UTC)
	stopped := item7("run:3", ended)
	stopped.Status, stopped.Class, stopped.Message = "interrupted", "", ""
	f := &fakeSweep{threads: []wakewatch.FailedThread{stopped, item7("run:9", ended.Add(-25*time.Hour))}}
	f.threads[1].ID = "mcp:launch:old"
	if _, err := wakewatch.ProviderErrors(f.deps(t.TempDir(), ended.Add(time.Hour))); err != nil || len(f.posts) != 0 {
		t.Fatalf("%v %q", err, f.posts)
	}
}

// Claude Code compacts an idle session "before the prompt cache expired" and prints what it restored under the last
// turn's "✻ … done" line. A tab that stopped on a provider error and was then compacted while idle still sits on that
// error (seen live on the ThinkPad AXI tab 12-04; the screen check read the restored "⎿ Read …" lines as the last reply).
func TestAnIdleCompactionUnderAProviderErrorStillReadsAsAStop(t *testing.T) {
	s := pane(t, "thinkpad-compacted.txt")
	line, _, ok := wakewatch.ProviderStop(s)
	if !ok || line != "API Error: Connection lost mid-response. The response above may be incomplete." {
		t.Fatalf("stop %v %q", ok, line)
	}
	// a new turn after the compaction is no stop
	if _, _, ok := wakewatch.ProviderStop(strings.Replace(s, "\n                                                                                                    ✔",
		"\n\n> carry on\n\n⏺ Back on it.\n                                                                                                    ✔", 1)); ok {
		t.Fatal("a reply after the compaction read as a stop")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "provider-tabs.txt"), []byte("thinkpad axi:lead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeSweep{screens: map[string]string{"thinkpad axi:lead": s}}
	if _, err := wakewatch.ProviderErrors(f.deps(home, time.Date(2026, 12, 3, 13, 55, 0, 0, time.UTC))); err != nil || len(f.sentTab) != 1 {
		t.Fatalf("%v sent %q", err, f.sentTab)
	}
}

// A failed run on another machine names that machine, and is never "restarted" with the Mac's t3, which cannot reach it.
func TestAFailedRunOnAnotherMachineNamesItAndIsNotRestartedFromTheMac(t *testing.T) {
	ended := time.Date(2026, 12, 3, 23, 0, 15, 0, time.UTC)
	oom := item7("run:3", ended)
	oom.Env = "legion"
	cf := cloudflare("run:4", ended)
	cf.Env = "legion"
	f := &fakeSweep{threads: []wakewatch.FailedThread{oom, cf}}
	if _, err := wakewatch.ProviderErrors(f.deps(t.TempDir(), ended.Add(3*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(f.sentThread) != 0 || len(f.posts) != 2 {
		t.Fatalf("sent %q posts %q", f.sentThread, f.posts)
	}
	for _, p := range f.posts {
		if !strings.HasPrefix(p, "ALERT ") || !strings.Contains(p, " on legion") {
			t.Errorf("post %q: want an ALERT naming legion", p)
		}
	}
}

// The ThinkPad AXI lead (tmux axi:lead) died 12-03 17:51 +04 on "API Error: Connection lost mid-response" and sat 24 h;
// its screen did not read as a stop. Its own transcript does: the last turn's entry is the API error, the session idle.
func TestABoxTabWhoseTranscriptEndsOnAnAPIErrorWakesCriusOnce(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "provider-tabs.txt"), []byte("thinkpad axi:lead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := paneRaw(t, "thinkpad-axi-lead.session")
	// the screen shows nothing the screen check knows: an ordinary idle tab
	f := &fakeSweep{screens: map[string]string{"thinkpad axi:lead": pane(t, "legion-idle.txt")},
		session: map[string]string{"thinkpad axi:lead": sess}}
	died := time.Date(2026, 12, 3, 13, 51, 4, 7e6, time.UTC)
	// 8 min after: not yet
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(8*time.Minute))); err != nil || len(f.posts) != 0 {
		t.Fatalf("8 min: %v %q", err, f.posts)
	}
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(12*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 1 || !strings.HasPrefix(f.posts[0], "ALERT ") || len(f.crius) != 1 || len(f.sentTab) != 0 {
		t.Fatalf("12 min: posts %q crius %q sent %q", f.posts, f.crius, f.sentTab)
	}
	for _, want := range []string{"thinkpad axi:lead", "0a0a0a0a-1111-4222-8333-444444444444",
		"API Error: Connection lost mid-response.", died.Local().Format("2006-01-02 15:04")} {
		if !strings.Contains(f.posts[0], want) {
			t.Errorf("alert %q does not name %q", f.posts[0], want)
		}
	}
	// 24 h on the same error: quiet
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(24*time.Hour))); err != nil || len(f.posts) != 1 {
		t.Fatalf("24 h: %v %q", err, f.posts)
	}
	// someone typed to it: the transcript moves on, quiet; then a new API error 10+ min old wakes again
	nudge := `{"type":"user","isSidechain":false,"timestamp":"2026-12-04T14:01:19.000Z","message":{"role":"user","content":"carry on"}}`
	f.session["thinkpad axi:lead"] = sess + nudge + "\n"
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(25*time.Hour))); err != nil || len(f.posts) != 1 {
		t.Fatalf("moved on: %v %q", err, f.posts)
	}
	again := `{"type":"assistant","isSidechain":false,"isApiErrorMessage":true,"timestamp":"2026-12-04T15:00:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response. The response above may be incomplete."}]}}`
	f.session["thinkpad axi:lead"] = sess + nudge + "\n" + again + "\n"
	if _, err := wakewatch.ProviderErrors(f.deps(home, time.Date(2026, 12, 4, 15, 11, 0, 0, time.UTC))); err != nil || len(f.posts) != 2 {
		t.Fatalf("second stop: %v %q", err, f.posts)
	}
}

// What the transcript check must not read as a stop: a "Retrying" line, a reply after the error, a session that is busy,
// an idle compaction after the error (still a stop), and a session with no API error at all.
func TestSessionStopReadsOnlyALastTurnThatDiedOnAnAPIError(t *testing.T) {
	sess := paneRaw(t, "thinkpad-axi-lead.session")
	first, rest, _ := strings.Cut(sess, "\n")
	compact := `{"type":"system","subtype":"compact_boundary","isSidechain":false,"timestamp":"2026-12-03T14:40:00.000Z","content":"Conversation compacted"}
{"type":"user","isSidechain":false,"isCompactSummary":true,"timestamp":"2026-12-03T14:40:00.100Z","message":{"role":"user","content":"This session is being continued"}}
{"type":"user","isSidechain":false,"isMeta":true,"timestamp":"2026-12-03T14:40:00.200Z","message":{"role":"user","content":"restored"}}
{"type":"system","subtype":"informational","isSidechain":false,"timestamp":"2026-12-03T14:40:00.300Z","content":"Compacted while idle"}
`
	for name, c := range map[string]struct {
		answer string
		stop   bool
	}{
		"as recorded":     {sess, true},
		"compacted after": {sess + compact, true},
		"retrying":        {strings.Replace(sess, "API Error: Connection lost mid-response.", "API Error: Connection lost mid-response. Retrying in 4s", 1), false},
		"busy":            {strings.Replace(first, `"status":"idle"`, `"status":"busy"`, 1) + "\n" + rest, false},
		"replied after":   {sess + `{"type":"assistant","isSidechain":false,"timestamp":"2026-12-03T14:00:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Back."}]}}` + "\n", false},
		"sign-in":         {strings.Replace(sess, "API Error: Connection lost mid-response.", "API Error: 401 authentication_error · Please run /login", 1), false},
		"no error":        {strings.Replace(sess, `"isApiErrorMessage":true`, `"isApiErrorMessage":false`, 1), false},
		"no session":      {"", false},
	} {
		look, err := wakewatch.ReadSession(c.answer)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if look.Stopped != c.stop {
			t.Errorf("%s: stopped %v, want %v (%+v)", name, look.Stopped, c.stop, look)
		}
	}
	if _, err := wakewatch.ReadSession(first + "\n/x.jsonl\n{\"type\":\"user\",\"timesta"); err == nil {
		t.Error("a line cut short read as fine")
	}
}

// A session that cannot be read is a failed look, said on the second sweep in a row, never "no stop".
func TestASessionThatCannotBeReadIsLoud(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "provider-tabs.txt"), []byte("thinkpad axi:lead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeSweep{screens: map[string]string{"thinkpad axi:lead": pane(t, "legion-idle.txt")}, session: map[string]string{}}
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	for i := range 2 {
		if _, err := wakewatch.ProviderErrors(f.deps(home, now.Add(time.Duration(i)*5*time.Minute))); err == nil {
			t.Fatalf("sweep %d: no error", i)
		}
	}
	if len(f.posts) != 1 || !strings.Contains(f.posts[0], "could not look at the session of tab thinkpad axi:lead") {
		t.Fatalf("posts %q", f.posts)
	}
}

func paneRaw(t *testing.T, name string) string {
	b, err := os.ReadFile(filepath.Join("testdata", "provider", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A tab whose stop is old by the time the sweep sees it (the sweep was down, or the screen hid it) is said, not restarted
// blind; a fresh stop on the screen is still restarted, and its session then says nothing more for it.
func TestAnOldStopIsSaidAndAFreshOneRestartedOnce(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "provider-tabs.txt"), []byte("thinkpad axi:lead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := paneRaw(t, "thinkpad-axi-lead.session")
	died := time.Date(2026, 12, 3, 13, 51, 4, 7e6, time.UTC)
	stopped := pane(t, "thinkpad-compacted.txt")
	f := &fakeSweep{screens: map[string]string{"thinkpad axi:lead": stopped}, session: map[string]string{"thinkpad axi:lead": sess}}
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(40*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(f.sentTab) != 0 || len(f.posts) != 1 || !strings.HasPrefix(f.posts[0], "ALERT tab thinkpad axi:lead (Claude Code session") {
		t.Fatalf("old stop: sent %q posts %q", f.sentTab, f.posts)
	}

	// fresh: restarted by the screen check; it dies again 3 min later, the screen check says so; the session check,
	// 10 min on, does not say the same death a second time
	home = t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "provider-tabs.txt"), []byte("thinkpad axi:lead\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f = &fakeSweep{screens: map[string]string{"thinkpad axi:lead": stopped}, session: map[string]string{"thinkpad axi:lead": sess}}
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(3*time.Minute))); err != nil || len(f.sentTab) != 1 {
		t.Fatalf("fresh: %v sent %q", err, f.sentTab)
	}
	nudge := `{"type":"user","isSidechain":false,"timestamp":"2026-12-03T13:54:05.000Z","message":{"role":"user","content":"continue"}}`
	again := `{"type":"assistant","isSidechain":false,"isApiErrorMessage":true,"timestamp":"2026-12-03T13:57:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"API Error: Connection lost mid-response. The response above may be incomplete."}]}}`
	f.session["thinkpad axi:lead"] = sess + nudge + "\n" + again + "\n"
	f.screens["thinkpad axi:lead"] = strings.Replace(stopped, "✻ Worked for 14m 12s · done 5:51 PM", "✻ Worked for 2m 1s · done 5:57 PM", 1)
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(8*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if len(f.sentTab) != 1 || len(f.posts) != 2 || !strings.Contains(f.posts[1], "stopped again on a provider error") {
		t.Fatalf("again: sent %q posts %q", f.sentTab, f.posts)
	}
	if _, err := wakewatch.ProviderErrors(f.deps(home, died.Add(20*time.Minute))); err != nil || len(f.posts) != 2 || len(f.crius) != 2 {
		t.Fatalf("session after the screen said it: %v posts %q", err, f.posts)
	}
}

// Each T3 store that cannot be read is its own failed look; the stores read still count.
func TestAStoreThatCannotBeReadIsLoudAndHidesNoOther(t *testing.T) {
	ended := time.Date(2026, 12, 3, 23, 0, 15, 0, time.UTC)
	f := &fakeSweep{threads: []wakewatch.FailedThread{item7("run:3", ended)},
		threadsErr: errors.Join(wakewatch.EnvError{Env: "legion", Err: errors.New("ssh: exit status 255")})}
	home := t.TempDir()
	for i := range 2 {
		if _, err := wakewatch.ProviderErrors(f.deps(home, ended.Add(time.Duration(i+1)*5*time.Minute))); err == nil {
			t.Fatalf("sweep %d: no error", i)
		}
	}
	if len(f.posts) != 2 || !strings.Contains(f.posts[0], "Killed: out of memory.") ||
		!strings.Contains(f.posts[1], "could not look at the T3 Code threads on legion") {
		t.Fatalf("posts %q", f.posts)
	}
}
