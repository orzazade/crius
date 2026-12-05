package wakewatch

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
	"github.com/orzazade/crius/internal/testutil"
)

// 12-05: a T3 thread on a linked box (m1 on the Legion) asked the owner two questions only in its last reply. A Mac lead
// tab idle 10 min whose last reply asks the owner gets a queue row; the thread got none, and the owner saw it about an
// hour later, only because the watchdog woke Crius. A thread whose last reply asks the owner gets a row by the same
// rules as a tab: after 10 min, held when that turn also posted the NEED-OWNER or GOAL ask, closed only by the owner or
// Crius, rewritten by the thread's next ask. The fixtures here are neutral; the shape is the 12-05 reply.

const twoAsks = "The fix is ready on its branch. Two things need you before I file it:\n\n" +
	"1. Which ticket should the access fix go under: the open one, or a new one?\n" +
	"2. What discount % should partner users get on the price page?\n\n" +
	"Both decide what I build next. ❓"

// askHome is a Crius home with the shop team's bus and an owner queue, and RemoteThreadsFile holding lines.
func askHome(t *testing.T, lines, bus string) string {
	t.Helper()
	home := remoteHome(t, lines)
	testutil.Write(t, filepath.Join(home, "bus", "shop.log"), bus)
	if err := ownerqueue.Init(home, stamp(t0.Add(-3*time.Hour))); err != nil {
		t.Fatal(err)
	}
	return home
}

// threadRows gives the queue's rows read from a thread or a tab (Screen set).
func threadRows(t *testing.T, home string, now time.Time) []ownerqueue.Row {
	t.Helper()
	q, err := ownerqueue.List(home, now)
	if err != nil {
		t.Fatal(err)
	}
	var out []ownerqueue.Row
	for _, r := range q.Rows {
		if r.Screen != "" {
			out = append(out, r)
		}
	}
	return out
}

func boxThread(updated time.Time, reply string) *fake {
	return &fake{threads: map[string]T3Thread{"legion/mcp:m1": {Status: "completed", Updated: updated, LastReply: reply}}}
}

// The red case: idle past 10 min, the reply asks the owner two questions, nothing on the bus: one open row that carries
// both questions, and no row before the 10 min are up.
func TestABoxThreadWhoseLastReplyAsksTheOwnerGetsAQueueRow(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := boxThread(t0.Add(-4*time.Minute), twoAsks)
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 0 {
		t.Fatalf("a row after 4 min, before the thread was idle 10 min: %+v", rows)
	}
	runOnce(t, home, f, t0.Add(7*time.Minute))
	rows := threadRows(t, home, t0.Add(7*time.Minute))
	if len(rows) != 1 || rows[0].State != ownerqueue.Open || rows[0].Screen != "shop:m1" || rows[0].From != "shop" {
		t.Fatalf("want one open row from shop:m1, got %+v", rows)
	}
	for _, want := range []string{"Which ticket should the access fix go under", "What discount % should partner users get"} {
		if !strings.Contains(rows[0].Do, want) {
			t.Errorf("the row does not carry %q:\n%s", want, rows[0].Do)
		}
	}
	if !strings.Contains(rows[0].Title, "What discount % should partner users get") {
		t.Errorf("title %q", rows[0].Title)
	}
	runOnce(t, home, f, t0.Add(12*time.Minute))
	if rows := threadRows(t, home, t0.Add(12*time.Minute)); len(rows) != 1 {
		t.Fatalf("the same ask made %d rows: %+v", len(rows), rows)
	}
}

// Keyed on "a thread whose last reply asks the owner", not on a box: a Mac thread's ask gets a row too.
func TestAMacThreadWhoseLastReplyAsksTheOwnerGetsAQueueRow(t *testing.T) {
	home := askHome(t, "", "")
	testutil.Write(t, filepath.Join(home, "roles", "shop.lead.json"),
		`{"session_id":"s-shop","project":"shop","role":"lead","time":"2026-10-21T21:00:00Z"}`)
	testutil.Write(t, filepath.Join(home, "sessions", "s-shop.json"), `{"session_id":"s-shop","t3_thread":"th-shop"}`)
	f := &fake{threads: map[string]T3Thread{"th-shop": {Status: "completed", Updated: t0.Add(-15 * time.Minute), LastReply: twoAsks}}}
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 1 || rows[0].Screen != "shop:lead" {
		t.Fatalf("want one row from the Mac thread shop:lead, got %+v", rows)
	}
}

// Negative controls: a reply that asks nothing makes no row, whatever its end.
func TestABoxReplyThatAsksNothingMakesNoRow(t *testing.T) {
	for _, reply := range []string{
		"Pushed the fix. Waiting on the test run. Needs owner: nothing. ⏳",
		"Landed and checked live. Nothing needs you. ✅",
		"Rebased on main; 412 tests pass.",
		"Next I write the price table test.",
	} {
		home := askHome(t, "shop:m1 legion mcp:m1\n", "")
		f := boxThread(t0.Add(-40*time.Minute), reply)
		runOnce(t, home, f, t0)
		runOnce(t, home, f, t0.Add(5*time.Minute))
		if rows := threadRows(t, home, t0.Add(5*time.Minute)); len(rows) != 0 {
			t.Errorf("%q made a row: %+v", reply, rows)
		}
	}
}

// Held as a tab's ask is: the same turn posted the ask as a NEED-OWNER, which is a row of its own already.
func TestABoxAskAlsoPostedAsNeedOwnerIsHeld(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n",
		stamp(t0.Add(-20*time.Minute))+" NEED-OWNER shop:m1 -> crius:lead — which ticket for the access fix, and the partner discount %\n")
	f := boxThread(t0.Add(-20*time.Minute), twoAsks)
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 0 {
		t.Fatalf("an ask posted as NEED-OWNER in the same turn made a second row: %+v", rows)
	}
	held, err := ownerqueue.ScreenHeld(home, t0)
	if err != nil || len(held) != 1 || !strings.Contains(held[0], "shop:m1") {
		t.Fatalf("want the ask named as held, got %q, %v", held, err)
	}
}

// The thread's next ask rewrites its row; a later reply that asks nothing does not close it (only the owner or Crius do).
func TestABoxThreadsNextAskRewritesItsRowAndAQuietReplyKeepsIt(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	runOnce(t, home, f, t0)
	f.threads["legion/mcp:m1"] = T3Thread{Status: "completed", Updated: t0.Add(5 * time.Minute),
		LastReply: "One more: may I drop the old price page? ❓"}
	runOnce(t, home, f, t0.Add(20*time.Minute))
	rows := threadRows(t, home, t0.Add(20*time.Minute))
	if len(rows) != 1 || !strings.Contains(rows[0].Do, "may I drop the old price page") {
		t.Fatalf("want the one row rewritten with the next ask, got %+v", rows)
	}
	f.threads["legion/mcp:m1"] = T3Thread{Status: "completed", Updated: t0.Add(25 * time.Minute),
		LastReply: "Holding until the owner answers. ⏳"}
	runOnce(t, home, f, t0.Add(40*time.Minute))
	if rows := threadRows(t, home, t0.Add(40*time.Minute)); len(rows) != 1 || rows[0].State != ownerqueue.Open {
		t.Fatalf("a reply that asks nothing closed the row: %+v", rows)
	}
}

// A WAIT that runs keeps the thread's idle alerts quiet, not what it asks the owner (as a tab's ask with its WAIT).
func TestABoxThreadOnAWaitStillHasItsAskQueued(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n",
		stamp(t0.Add(-30*time.Minute))+" WAIT shop:m1 -> crius:lead — waiting for the owner on the ticket and the discount\n")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 1 {
		t.Fatalf("want the ask queued while its WAIT runs, got %+v", rows)
	}
	if w := t3Wakes(f, "mcp:m1"); len(w) != 0 {
		t.Errorf("a thread on a WAIT woke Crius: %q", w)
	}
}

// A box that cannot be read is said, loud and naming the box, and makes no row: never a quiet "no asks".
func TestABoxWhoseThreadsCannotBeReadIsLoudAndMakesNoRow(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	f.remoteErr = map[string]error{"legion": errors.New("ssh: connect to host legion: no route")}
	runOnce(t, home, f, t0)
	runOnce(t, home, f, t0.Add(5*time.Minute))
	all := strings.Join(failedLooks(f), "\n")
	if !strings.Contains(all, "on legion") || !strings.Contains(all, "no route") || !strings.Contains(all, "what it asks the owner is not known") {
		t.Fatalf("the failed read of legion was not said as such: %q (all: %q)", all, f.sent)
	}
	if rows := threadRows(t, home, t0.Add(5*time.Minute)); len(rows) != 0 {
		t.Errorf("an unread box made a row: %+v", rows)
	}
}

// crius-wakewatch t3-remote says what a box thread asks the owner and that it would be queued.
func TestT3RemoteDrySaysTheBoxAsk(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	lines, failed := T3RemoteDry(f.deps(home, t0))
	all := strings.Join(lines, "\n")
	if failed || !strings.Contains(all, "owner queue: shop:m1 asks the owner: Both decide what I build next. ❓") {
		t.Fatalf("failed %v:\n%s", failed, all)
	}
	if rows := threadRows(t, home, t0); len(rows) != 0 {
		t.Errorf("the dry run wrote a row: %+v", rows)
	}
}

// A thread's ask that the queue cannot take is said, never dropped quietly.
func TestABoxAskTheQueueCannotTakeIsLoud(t *testing.T) {
	home := remoteHome(t, "shop:m1 legion mcp:m1\n") // no owner queue set up
	testutil.Write(t, filepath.Join(home, "bus", "shop.log"), "")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	runOnce(t, home, f, t0)
	if all := strings.Join(f.sent, "\n"); !strings.Contains(all, "could not put a lead tab's or T3 thread's ask in the owner queue") {
		t.Fatalf("not said: %q", f.sent)
	}
}

// The tabs and the threads are read apart: a tab read that failed does not keep a thread's ask from the queue.
func TestABoxAskReachesTheQueueWhenTheTabsCannotBeRead(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := boxThread(t0.Add(-15*time.Minute), twoAsks)
	f.scrErr = errors.New("cmux: socket timed out")
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 1 {
		t.Fatalf("want the thread's ask queued with the tabs unread, got %+v", rows)
	}
}

// Review of f4abef6, P2-1: a tab's ask is read only for a lead. A thread that is no lead's asks the owner only with the
// ❓ status mark ("blocked on the owner", which the idle rule keeps quiet for it); a bare question or an ask label from
// it is for its lead. A lead's thread asks by the tab rule (a question, a label or ❓).
func TestOnlyALeadsThreadAsksWithoutTheQuestionMark(t *testing.T) {
	const bare = "The graph check found 2 gaps.\nShall I re-run it with the new rules?"
	home := askHome(t, "shop:m1 legion mcp:m1\nshop:lead legion mcp:l1\nshop:qa legion mcp:q1\n", "")
	testutil.Write(t, filepath.Join(home, "projects.toml"), "[projects.shop]\nname = \"Shop\"\ncwd = [\"/x\"]\nleads = { lead = \"/nowhere/STATUS.md\" }\n")
	f := &fake{threads: map[string]T3Thread{
		"legion/mcp:m1": {Status: "completed", Updated: t0.Add(-15 * time.Minute), LastReply: bare},
		"legion/mcp:l1": {Status: "completed", Updated: t0.Add(-15 * time.Minute), LastReply: bare},
		"legion/mcp:q1": {Status: "completed", Updated: t0.Add(-15 * time.Minute), LastReply: "Needs you: pick the test tenant"},
	}}
	runOnce(t, home, f, t0)
	rows := threadRows(t, home, t0)
	if len(rows) != 1 || rows[0].Screen != "shop:lead" {
		t.Fatalf("want one row, from the lead's thread, got %+v", rows)
	}
}

// Review of f4abef6, P2-2: a message to the thread after its ask (the owner answered in the thread, or Crius clicked)
// means the ask is answered or being answered: no row.
func TestABoxAskAnsweredInItsThreadMakesNoRow(t *testing.T) {
	home := askHome(t, "shop:m1 legion mcp:m1\n", "")
	f := &fake{threads: map[string]T3Thread{"legion/mcp:m1": {Status: "completed", Updated: t0.Add(-15 * time.Minute),
		LastReply: twoAsks, Unanswered: true}}}
	runOnce(t, home, f, t0)
	if rows := threadRows(t, home, t0); len(rows) != 0 {
		t.Fatalf("an ask answered in its thread made a row: %+v", rows)
	}
}

// 12-06 01:01 live: m1's new ask (start a VM) was "held: its NEED-OWNER q202", an older ask Crius had closed hours
// before. T3 gives a thread's last change in UTC; the queue's stamps are local time, and the two were compared as text,
// so on the Mac (+04) the 00:28 ask read as 20:28, before q202 was answered. A hold comes only from the same turn.
func TestABoxAskIsNotHeldByAnOlderClosedNeedOwnerWhenT3GivesUTC(t *testing.T) {
	saved := time.Local
	time.Local = time.FixedZone("+04", 4*60*60)
	defer func() { time.Local = saved }()
	now := time.Date(2026, 12, 6, 1, 1, 0, 0, time.Local)
	home := askHome(t, "shop:m1 legion mcp:m1\n",
		now.Add(-3*time.Hour).Format("2006-01-02T15:04")+" NEED-OWNER shop:m1 -> crius:lead — which ticket for the access fix\n"+
			now.Add(-2*time.Hour).Format("2006-01-02T15:04")+" DECISION crius:lead -> shop:m1 — [queue q1] owner: the open one\n")
	f := &fake{threads: map[string]T3Thread{"legion/mcp:m1": {Status: "completed", Updated: now.Add(-33 * time.Minute).UTC(),
		LastReply: "Blocked only on the test VM: someone has to start it (the owner, or Monday's auto-start). ❓"}}}
	runOnce(t, home, f, now)
	rows := threadRows(t, home, now)
	if len(rows) != 1 || rows[0].State != ownerqueue.Open || !strings.Contains(rows[0].Do, "start it") {
		held, _ := ownerqueue.ScreenHeld(home, now)
		t.Fatalf("want the new ask as an open row, got %+v; held %q", rows, held)
	}
}
