package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/testutil"
)

// handLaunched writes the session file crius-hook leaves for a T3 thread started by hand (t3_thread_launch) with a
// free title: no "<project> · <role>" in its name, so role "unknown" and no role file.
func handLaunched(t *testing.T, home, sid, thread, name string) {
	t.Helper()
	testutil.Write(t, filepath.Join(home, "sessions", sid+".json"), `{"session_id":"`+sid+`","state":"ended","event":"SessionEnd",`+
		`"time":"2026-12-04T18:26:08+04:00","cwd":"/x/.t3/worktrees/repo/feature","name":"`+name+`","role":"unknown",`+
		`"t3_thread":"`+thread+`","config":"/x/.claude-work-max"}`)
}

// 12-04 FU-SKU-ROLE-UNFILED: sku-96965:lead ran as T3 thread mcp:launch:dfabea95… started by hand, with no role file.
// Its NEEDs reached the bus, but crius:lead's DECISIONs to it were never handed to its thread. A line posted from a
// T3 thread as project:role whose role has no file now files the role to that thread, so the answer reaches it.
func TestAPostFromAnUnfiledThreadFilesItsRoleSoTheAnswerIsDelivered(t *testing.T) {
	home, log := setup(t)
	log = ownBus(t, home, "sku-96965")
	roles(t, home)
	thread := "mcp:launch:dfabea955b9f1df7625bdbd8595ce9a52c584f4634fbbddb3794cc2274cc0be8"
	handLaunched(t, home, "3eb8e636", thread, "96965 SKU Builder: modern, faster Angular 22")
	t.Setenv("T3CODE_THREAD_ID", thread)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "3eb8e636")
	rc, errs := post(t, at("2026-12-04T18:13"), log, "NEED", "sku-96965:lead", "crius:lead", "Please complete gitops PR 9027")
	if rc != 0 {
		t.Fatalf("NEED rc %d: %s", rc, errs)
	}
	if !strings.Contains(errs, "filed sku-96965:lead as T3 thread "+thread) {
		t.Errorf("NEED stderr %q: want it to say the role was filed", errs)
	}
	s, err := sessionstate.ReadRole(filepath.Join(home, "roles"), "sku-96965", "lead")
	if err != nil {
		t.Fatalf("no role file for sku-96965:lead after its post from thread %s: %v", thread, err)
	}
	if s.Thread != thread || s.SessionID != "3eb8e636" || s.Filed != "/x/.claude-work-max" {
		t.Errorf("role file %+v", s)
	}

	// crius:lead answers from its own thread
	t.Setenv("T3CODE_THREAD_ID", "th-crius")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "c")
	fake := fakeT3(t, home)
	rc, errs = post(t, at("2026-12-04T18:14"), log, "DECISION", "crius:lead", "sku-96965:lead", "PR 9027 completed")
	if rc != 0 {
		t.Fatalf("DECISION rc %d: %s", rc, errs)
	}
	if calls := readOr(t, filepath.Join(fake, "calls")); calls != "thread send "+thread+" -\n" {
		t.Errorf("t3 calls %q: want the DECISION handed to the thread", calls)
	}
}

// 12-04 FU-SYNAPSE-ROLE-STALE: bus-post said synapse:lead has no live session while its T3 thread mcp:launch:f7968d0b…
// ran. Once the thread has posted as synapse:lead, an ASK to it goes to the thread, not "no live session".
func TestAnAskToAThreadThatPostedAsTheRoleIsNotNoLiveSession(t *testing.T) {
	home, log := setup(t)
	log = ownBus(t, home, "synapse")
	roles(t, home)
	thread := "mcp:launch:f7968d0b298ad2b1d6fdd670985dbbbfcaafcf83bfd253b0065e87dc76cacf01"
	handLaunched(t, home, "e583f0c0", thread, "Synapse: port to Rust, end to end (full send)")
	t.Setenv("T3CODE_THREAD_ID", thread)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "e583f0c0")
	if rc, errs := post(t, at("2026-12-04T20:34"), log, "INFO", "synapse:lead", "crius:lead", "APPLYING NOW"); rc != 0 {
		t.Fatalf("INFO rc %d: %s", rc, errs)
	}
	t.Setenv("T3CODE_THREAD_ID", "th-crius")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "c")
	fake := fakeT3(t, home)
	rc, errs := post(t, at("2026-12-04T20:35"), log, "ASK", "crius:lead", "synapse:lead", "Quote the owner's exact words")
	if rc != 0 || strings.Contains(errs, "no live session") {
		t.Fatalf("ASK rc %d, stderr %q: want it handed to the thread", rc, errs)
	}
	if calls := readOr(t, filepath.Join(fake, "calls")); calls != "thread send "+thread+" -\n" {
		t.Errorf("t3 calls %q", calls)
	}
}

// A thread is one role: Crius's own thread posting as another role (a relay) must not file that role to itself, or
// the role's answers would land in Crius's thread.
func TestAThreadFiledAsOneRoleIsNotFiledAsAnother(t *testing.T) {
	home, log := setup(t)
	log = ownBus(t, home, "axon")
	roles(t, home)
	t.Setenv("T3CODE_THREAD_ID", "th-crius")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "c")
	testutil.Write(t, filepath.Join(home, "sessions", "c.json"), `{"session_id":"c","t3_thread":"th-crius"}`)
	rc, errs := post(t, at("2026-12-04T21:00"), log, "INFO", "axon:lead", "crius:lead", "relayed")
	if rc != 0 {
		t.Fatalf("rc %d: %s", rc, errs)
	}
	if _, err := os.Stat(filepath.Join(home, "roles", "axon.lead.json")); err == nil {
		t.Fatalf("axon:lead filed to Crius's own thread; stderr %q", errs)
	}
	if !strings.Contains(errs, "th-crius is already filed as crius:lead") {
		t.Errorf("stderr %q: want why it was not filed", errs)
	}
}

// A NEED from a sender with no role file, posted from no T3 thread, is posted, and says loudly that answers will not
// reach it and how to fix that.
func TestANeedFromASenderNobodyCanAnswerSaysSo(t *testing.T) {
	home, log := setup(t)
	roles(t, home)
	rc, errs := post(t, at("2026-12-04T21:00"), log, "NEED", "sku-96965:lead", "crius:lead", "Please complete PR 9027")
	if rc != 0 || !strings.Contains(busText(t, log), "NEED sku-96965:lead -> crius:lead") {
		t.Fatalf("rc %d: %s", rc, errs)
	}
	if !strings.Contains(errs, "answers to sku-96965:lead will not reach it") ||
		!strings.Contains(errs, "crius-spawn -adopt sku-96965 lead <thread id>") {
		t.Errorf("stderr %q", errs)
	}
}

// ownBus is the project's own bus log in home.
func ownBus(t *testing.T, home, project string) string {
	t.Helper()
	log := filepath.Join(home, "bus", project+".log")
	testutil.Write(t, log, "")
	return log
}

// Review P1: any process in a thread's env posts with its thread id — a subagent as synapse:qa, a tool as
// playbook:watch, a lead on another project's bus. None of them is filed to the thread (the thread would be taken from
// its lead); an ask from one says how to file it.
func TestOnlyALeadOnItsOwnBusIsFiledByItsPost(t *testing.T) {
	home, _ := setup(t)
	roles(t, home)
	thread := "mcp:launch:f7968d0b"
	handLaunched(t, home, "e583f0c0", thread, "Synapse: port to Rust, end to end (full send)")
	t.Setenv("T3CODE_THREAD_ID", thread)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "e583f0c0")
	syn, axon := ownBus(t, home, "synapse"), ownBus(t, home, "axon")
	for _, c := range []struct{ log, from string }{{syn, "synapse:qa"}, {syn, "playbook:watch"}, {axon, "synapse:lead"}} {
		rc, errs := post(t, at("2026-12-04T20:00"), c.log, "NEED", c.from, "crius:lead", "x")
		if rc != 0 {
			t.Fatalf("%s rc %d: %s", c.from, rc, errs)
		}
		p, r, _ := strings.Cut(c.from, ":")
		if _, err := os.Stat(filepath.Join(home, "roles", p+"."+r+".json")); err == nil {
			t.Errorf("%s on %s was filed to the thread", c.from, filepath.Base(c.log))
		}
		if !strings.Contains(errs, "only a lead posting on its own bus") || !strings.Contains(errs, "crius-spawn -adopt "+p+" "+r) {
			t.Errorf("%s: stderr %q", c.from, errs)
		}
	}
	// then the lead on its own bus is filed
	if rc, errs := post(t, at("2026-12-04T20:01"), syn, "INFO", "synapse:lead", "crius:lead", "x"); rc != 0 ||
		!strings.Contains(errs, "filed synapse:lead as T3 thread "+thread) {
		t.Fatalf("rc %d: %s", rc, errs)
	}
}
