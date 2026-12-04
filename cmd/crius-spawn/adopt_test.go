package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/sessionstate"
	"github.com/orzazade/crius/internal/testutil"
)

const (
	skuThread = "mcp:launch:dfabea955b9f1df7625bdbd8595ce9a52c584f4634fbbddb3794cc2274cc0be8"
	synThread = "mcp:launch:f7968d0b298ad2b1d6fdd670985dbbbfcaafcf83bfd253b0065e87dc76cacf01"
)

// the two 12-04 shapes: T3 threads started by hand with free titles, filed under role "unknown", each with a transcript
// in which it posted on the bus as its role; plus crius:lead filed as its own thread.
func twelveFour(t *testing.T) (home, user string) {
	t.Helper()
	home, user = t.TempDir(), t.TempDir()
	for _, s := range []struct{ sid, thread, name, sender, log, cfg string }{
		{"3eb8e636", skuThread, "96965 SKU Builder: modern, faster Angular 22", "sku-96965:lead", "sku-96965.log", ".claude-work-max"},
		{"e583f0c0", synThread, "Synapse: port to Rust, end to end (full send)", "synapse:lead", "synapse.log", ".claude-max2"},
	} {
		testutil.Write(t, filepath.Join(home, "sessions", s.sid+".json"), `{"session_id":"`+s.sid+`","state":"ended",`+
			`"time":"2026-12-04T18:26:08+04:00","name":"`+s.name+`","role":"unknown","t3_thread":"`+s.thread+`","config":"/c"}`)
		testutil.Write(t, filepath.Join(user, s.cfg, "projects", "-x", s.sid+".jsonl"),
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"bus-post ~/.crius/bus/`+
				s.log+` NEED `+s.sender+` crius:lead \"please\""}}]}}`+"\n")
		testutil.Write(t, filepath.Join(home, "bus", s.log), "2026-12-04T18:09 NEED "+s.sender+" -> crius:lead — please\n"+
			"2026-12-04T18:10 DECISION crius:lead -> "+s.sender+" — done\n")
	}
	// review P2-5: a thread whose brief only quotes a bus-post as sku-96965:lead did not post as it
	testutil.Write(t, filepath.Join(home, "sessions", "brief.json"), `{"session_id":"brief","time":"2026-12-04T19:00:00+04:00","role":"unknown","t3_thread":"th-brief"}`)
	testutil.Write(t, filepath.Join(user, ".claude", "projects", "-y", "brief.jsonl"),
		`{"type":"user","message":{"content":"post with: bus-post ~/.crius/bus/sku-96965.log NEED sku-96965:lead crius:lead \\"x\\" (tool_use)"}}`+"\n")
	testutil.Write(t, filepath.Join(home, "roles", "crius.lead.json"), `{"session_id":"c","project":"crius","role":"lead","t3_thread":"th-crius"}`)
	// an old sender, out of the window; one from a tab (no thread posted as it) that asks; a watcher that asks nothing
	testutil.Write(t, filepath.Join(home, "bus", "old.log"), "2026-11-01T10:00 NEED old:lead -> crius:lead — x\n"+
		"2026-12-04T17:00 NEED tab:lead -> crius:lead — y\n"+
		"2026-12-04T17:01 INFO crius:watchdog -> crius:lead — z\n")
	return home, user
}

// The morning demo: a dry run lists today's unfiled T3 roles with the command that files each, and changes nothing.
func TestUnfiledListsTodaysUnfiledThreadRolesWithTheCommand(t *testing.T) {
	home, user := twelveFour(t)
	now := time.Date(2026, 12, 4, 23, 55, 0, 0, time.Local)
	var out strings.Builder
	n, err := listUnfiled(home, user, now, 24*time.Hour, &out)
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"UNFILED sku-96965:lead: T3 thread " + skuThread + " (session 3eb8e636) posted as it. File it: crius-spawn -adopt sku-96965 lead " + skuThread,
		"UNFILED synapse:lead: T3 thread " + synThread + " (session e583f0c0) posted as it. File it: crius-spawn -adopt synapse lead " + synThread,
		"UNFILED tab:lead: posted at 2026-12-04T17:00 on old.log, but no T3 thread on this Mac posted as it",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "old:lead") || strings.Contains(got, "crius:lead:") || strings.Contains(got, "watchdog") {
		t.Errorf("out of the window or filed:\n%s", got)
	}
	if n != 3 {
		t.Errorf("n = %d", n)
	}
	if _, err := sessionstate.ReadRole(filepath.Join(home, "roles"), "synapse", "lead"); err == nil {
		t.Error("the dry run filed a role")
	}
}

// -adopt reads the thread back, then files it; a thread T3 does not know is refused and nothing is filed.
func TestAdoptFilesARunningThreadAfterReadingItBack(t *testing.T) {
	home, _ := twelveFour(t)
	now := time.Date(2026, 12, 4, 23, 55, 0, 0, time.Local)
	var asked []string
	show := func(id string) error {
		asked = append(asked, id)
		if id == "mcp:gone" {
			return errors.New("thread not found")
		}
		return nil
	}
	var out strings.Builder
	if err := adopt(home, "synapse", "lead", "mcp:gone", show, now, &out); err == nil || !strings.Contains(err.Error(), "thread not found") {
		t.Fatalf("err %v", err)
	}
	if err := adopt(home, "synapse", "lead", synThread, show, now, &out); err != nil {
		t.Fatal(err)
	}
	s, err := sessionstate.ReadRole(filepath.Join(home, "roles"), "synapse", "lead")
	if err != nil || s.Thread != synThread || s.SessionID != "e583f0c0" || !s.Started.Equal(now) {
		t.Fatalf("role %+v %v", s, err)
	}
	if !strings.Contains(out.String(), "OK synapse lead filed: T3 thread "+synThread+", session e583f0c0") {
		t.Errorf("out %q", out.String())
	}
	if len(asked) != 2 {
		t.Errorf("asked %v", asked)
	}
	// a thread is one role
	if err := adopt(home, "sku-96965", "lead", synThread, show, now, &out); err == nil ||
		!strings.Contains(err.Error(), "already filed as synapse:lead") {
		t.Errorf("err %v", err)
	}
}

// Review P1/P2-6: -adopt names the file that holds a thread filed as another role, and leaves a role filed to a live
// cmux tab alone until that role is closed.
func TestAdoptRefusesAThreadFiledElsewhereAndALiveTabRole(t *testing.T) {
	home, _ := twelveFour(t)
	now := time.Date(2026, 12, 4, 23, 55, 0, 0, time.Local)
	ok := func(string) error { return nil }
	var out strings.Builder
	testutil.Write(t, filepath.Join(home, "roles", "synapse.qa.json"), `{"session_id":"e583f0c0","project":"synapse","role":"qa","t3_thread":"`+synThread+`"}`)
	err := adopt(home, "synapse", "lead", synThread, ok, now, &out)
	if err == nil || !strings.Contains(err.Error(), "already filed as synapse:qa ("+filepath.Join(home, "roles", "synapse.qa.json")+")") {
		t.Errorf("err %v", err)
	}
	testutil.Write(t, filepath.Join(home, "roles", "sku-96965.lead.json"), `{"session_id":"tab1","project":"sku-96965","role":"lead","workspace":"ws","surface":"sf"}`)
	if err := adopt(home, "sku-96965", "lead", skuThread, ok, now, &out); err == nil || !strings.Contains(err.Error(), "crius-spawn -close sku-96965 lead") {
		t.Fatalf("err %v", err)
	}
	if err := sessionstate.CloseRole(filepath.Join(home, "roles"), "sku-96965", "lead", "tab1"); err != nil {
		t.Fatal(err)
	}
	if err := adopt(home, "sku-96965", "lead", skuThread, ok, now, &out); err != nil {
		t.Fatalf("after close: %v", err)
	}
	if s, err := sessionstate.ReadRole(filepath.Join(home, "roles"), "sku-96965", "lead"); err != nil || s.Thread != skuThread || s.Surface != "" {
		t.Errorf("role %+v %v", s, err)
	}
}
