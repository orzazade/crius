package wakewatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/orzazade/crius/internal/testutil"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
)

// withCardAccount puts one made-up Mac account in Accounts for the card tests.
func withCardAccount(t *testing.T) Account {
	t.Helper()
	old := Accounts
	a := Account{"acme-max7", "", "~/.claude-acme-max7"}
	Accounts = append(append([]Account{}, old...), a)
	t.Cleanup(func() { Accounts = old })
	return a
}

// cardRows gives the owner queue's rows wakewatch added for the sign-in watch.
func cardRows(t *testing.T, home string, now time.Time) []ownerqueue.Row {
	t.Helper()
	q, err := ownerqueue.List(home, now)
	if err != nil {
		t.Fatal(err)
	}
	var out []ownerqueue.Row
	for _, r := range q.Rows {
		if r.From == "crius:wakewatch" {
			out = append(out, r)
		}
	}
	return out
}

func cardHome(t *testing.T) string {
	t.Helper()
	home := setup(t, nil)
	if err := ownerqueue.Init(home, stamp(signinNow.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	return home
}

// A sign-in that ends soon puts one card in the owner queue, with the exact renew command and which sessions stop; later
// runs, the same day and the next, add no second card while it is open.
func TestSigninWarnAddsOneOwnerQueueCard(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	soon := map[string]string{a.Name: "ends-soon.json"}
	runSignin(t, home, signinNow, soon)
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 {
		t.Fatalf("want 1 owner queue card for the WARN sign-in, got %d: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.State != ownerqueue.Open || r.Title != "Renew the acme-max7 sign-in before 2026-11-19 23:00" ||
		r.Do != a.Renew() || !strings.Contains(r.Why, "Mac ~/.claude-acme-max7") || !strings.Contains(r.Why, "stop") {
		t.Fatalf("card: %+v", r)
	}
	for _, at := range []time.Duration{5 * time.Minute, time.Hour, 24 * time.Hour} {
		runSignin(t, home, signinNow.Add(at), soon)
		if rows := cardRows(t, home, signinNow.Add(at)); len(rows) != 1 {
			t.Fatalf("after %v: a second card for the same WARN: %+v", at, rows)
		}
	}
}

// WARN then EXPIRED is a new card (the old one is closed); back to OK closes the open card.
func TestSigninCardFollowsTheState(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	runSignin(t, home, signinNow, map[string]string{a.Name: "ends-soon.json"})
	runSignin(t, home, signinNow.Add(time.Hour), map[string]string{a.Name: "ended.json"})
	rows := cardRows(t, home, signinNow.Add(time.Hour))
	if len(rows) != 2 || rows[0].State != ownerqueue.Answered || rows[1].State != ownerqueue.Open ||
		rows[1].Title != "Renew the acme-max7 sign-in: it ended" || rows[1].Do != a.Renew() {
		t.Fatalf("WARN then EXPIRED: %+v", rows)
	}
	runSignin(t, home, signinNow.Add(2*time.Hour), map[string]string{a.Name: "ended.json"})
	if rows := cardRows(t, home, signinNow.Add(2*time.Hour)); len(rows) != 2 {
		t.Fatalf("a second EXPIRED card: %+v", rows)
	}
	runSignin(t, home, signinNow.Add(3*time.Hour), nil)
	rows = cardRows(t, home, signinNow.Add(3*time.Hour))
	if len(rows) != 2 || rows[1].State != ownerqueue.Answered || !strings.Contains(rows[1].Answer, "OK") {
		t.Fatalf("back to OK, the card stays open: %+v", rows)
	}
}

// Only a renewal is the owner's (coordinator 12-07): a failed read wakes Crius, on the second failed run in a row as
// before, and puts no card in the owner queue; the dry run cards nothing either.
func TestSigninUnreadWakesCriusAndAddsNoCard(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	down := map[string]string{a.Name: "err:exit status 69: claude not found"}
	runSignin(t, home, signinNow, down)
	got := runSignin(t, home, signinNow.Add(5*time.Minute), down)
	if len(got) != 1 || !strings.Contains(got[0], "UNREAD acme-max7") {
		t.Fatalf("second failed read did not wake Crius: %q", got)
	}
	if rows := cardRows(t, home, signinNow); len(rows) != 0 {
		t.Fatalf("a failed read put a card in the owner queue: %+v", rows)
	}
	SigninAlerts(Deps{Home: home, Now: signinNow, Falcon: falconOK, Login: logins(nil), Signin: reads(t, map[string]string{a.Name: "ended.json"}), Spool: spools(t, nil)})
	if rows := cardRows(t, home, signinNow); len(rows) != 0 {
		t.Fatalf("the dry run changed the queue: %+v", rows)
	}
}

// review 2 of 43fa5bb9: failed reads (a box off at night) between two WARN runs never make the owner's answered WARN
// card come back.
func TestSigninUnreadKeepsTheOwnersAnswer(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	soon := map[string]string{a.Name: "ends-soon.json"}
	runSignin(t, home, signinNow, soon)
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	if err := ownerqueue.Answer(home, signinNow, rows[0].ID, "done", "owner"); err != nil {
		t.Fatal(err)
	}
	down := map[string]string{a.Name: "err:ssh: no route to host"}
	runSignin(t, home, signinNow.Add(5*time.Minute), down)
	runSignin(t, home, signinNow.Add(10*time.Minute), down)
	runSignin(t, home, signinNow.Add(15*time.Minute), soon)
	if rows := cardRows(t, home, signinNow); len(rows) != 1 || rows[0].State != ownerqueue.Answered {
		t.Fatalf("after failed reads the answered WARN card came back: %+v", rows)
	}
}

// Account names where one starts with the other ("acme-max", "acme-max3") never touch each other's card.
func TestSigninCardOfANamePrefixIsItsOwn(t *testing.T) {
	old := Accounts
	Accounts = append(append([]Account{}, old...), Account{"acme-max", "", "~/.claude-acme-max"}, Account{"acme-max3", "", "~/.claude-acme-max3"})
	t.Cleanup(func() { Accounts = old })
	for _, c := range []struct{ warn, ok string }{{"acme-max3", "acme-max"}, {"acme-max", "acme-max3"}} {
		home := cardHome(t)
		by := map[string]string{c.warn: "ends-soon.json"}
		runSignin(t, home, signinNow, by)
		runSignin(t, home, signinNow.Add(5*time.Minute), by)
		rows := cardRows(t, home, signinNow)
		if len(rows) != 1 || rows[0].State != ownerqueue.Open || !strings.HasPrefix(rows[0].Title, "Renew the "+c.warn+" sign-in before") {
			t.Fatalf("%s WARN, %s OK: %+v", c.warn, c.ok, rows)
		}
	}
}

// runCards runs wakewatch once and gives every text it sent.
func runCards(t *testing.T, home string, now time.Time, by map[string]string) []string {
	t.Helper()
	f := &fake{signin: reads(t, by)}
	if err := Run(f.deps(home, now)); err != nil {
		t.Fatal(err)
	}
	return f.sent
}

func openCards(rows []ownerqueue.Row) []ownerqueue.Row {
	var out []ownerqueue.Row
	for _, r := range rows {
		if r.State == ownerqueue.Open {
			out = append(out, r)
		}
	}
	return out
}

// review of a6b3c4e5, P2-1: the queue decides whether a card is open, not wakewatch.json. A state file that lost the card
// (a save that failed, a state file that could not be read) must not open a second one.
func TestSigninCardLostFromStateOpensNoSecond(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	soon := map[string]string{a.Name: "ends-soon.json"}
	runSignin(t, home, signinNow, soon)
	path := filepath.Join(home, "state", "wakewatch.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	delete(st, "SigninCards")
	b, _ = json.Marshal(st)
	testutil.Write(t, path, string(b))
	runSignin(t, home, signinNow.Add(5*time.Minute), soon)
	if rows := openCards(cardRows(t, home, signinNow)); len(rows) != 1 {
		t.Fatalf("state lost the card: %d open cards: %+v", len(rows), rows)
	}
}

// review of a6b3c4e5, P2-2: a queue that was never set up says nothing; a broken one says so once a day, not every 20 min.
func TestSigninCardQueueFailureIsQuiet(t *testing.T) {
	a := withCardAccount(t)
	soon := map[string]string{a.Name: "ends-soon.json"}
	said := func(sent []string) int {
		n := 0
		for _, s := range sent {
			if strings.Contains(s, "renew card") {
				n++
			}
		}
		return n
	}
	home := setup(t, nil) // no queue
	n := 0
	for _, m := range []int{0, 25, 50} {
		n += said(runCards(t, home, signinNow.Add(time.Duration(m)*time.Minute), soon))
	}
	if n != 0 {
		t.Fatalf("a queue never set up woke Crius %d times", n)
	}
	home = cardHome(t)
	testutil.Write(t, filepath.Join(home, "state", "owner-queue.jsonl"), "not json\n")
	n = 0
	for _, m := range []int{0, 25, 50, 120} {
		n += said(runCards(t, home, signinNow.Add(time.Duration(m)*time.Minute), soon))
	}
	if n != 1 {
		t.Fatalf("a broken queue was said %d times in a day, want 1", n)
	}
	if n := said(runCards(t, home, signinNow.Add(24*time.Hour), soon)); n != 1 {
		t.Fatalf("next day: said %d times, want 1", n)
	}
}

// review of a6b3c4e5, P3-3: a failed read (a box off at night) never replaces an open WARN card.
func TestSigninUnreadKeepsTheOpenWarnCard(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	runSignin(t, home, signinNow, map[string]string{a.Name: "ends-soon.json"})
	down := map[string]string{a.Name: "err:ssh: no route to host"}
	for _, m := range []int{5, 10, 15} {
		runSignin(t, home, signinNow.Add(time.Duration(m)*time.Minute), down)
	}
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 || rows[0].State != ownerqueue.Open || !strings.HasPrefix(rows[0].Title, "Renew the acme-max7 sign-in before") {
		t.Fatalf("UNREAD changed the WARN card: %+v", rows)
	}
}

// A card the owner answered is not opened again while the state lasts.
func TestSigninOwnerAnsweredCardStaysAnswered(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	soon := map[string]string{a.Name: "ends-soon.json"}
	runSignin(t, home, signinNow, soon)
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	if err := ownerqueue.Answer(home, signinNow, rows[0].ID, "done", "owner"); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{5 * time.Minute, 24 * time.Hour} {
		runSignin(t, home, signinNow.Add(at), soon)
		if rows := cardRows(t, home, signinNow.Add(at)); len(rows) != 1 || rows[0].State != ownerqueue.Answered {
			t.Fatalf("after %v: the answered card came back: %+v", at, rows)
		}
	}
}

// review of a6b3c4e5, P3-1: the owner may answer a card between wakewatch's read of the queue and its close; that close
// has nothing left to do and is no failure.
func TestSigninCardCloseOfAnAnsweredCardIsFine(t *testing.T) {
	home := cardHome(t)
	id, err := ownerqueue.Add(home, signinNow, ownerqueue.Row{Title: "Renew the acme-max7 sign-in: it ended", From: cardFrom})
	if err != nil {
		t.Fatal(err)
	}
	if err := ownerqueue.Answer(home, signinNow, id, "renewed", "owner"); err != nil {
		t.Fatal(err)
	}
	if err := closeCard(Deps{Home: home, Now: signinNow}, id, "the sign-in is OK again"); err != nil {
		t.Fatalf("closing a card the owner answered: %v", err)
	}
}

// review 3 of 3b7f5106, P2: an account taken off accounts.toml (OffList) has its open card closed.
func TestSigninCardOfAnOffListAccountCloses(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	f := func() *fake {
		return &fake{signin: reads(t, map[string]string{a.Name: "ends-soon.json"}), login: logins(map[string]string{a.Name: "0123456789ab"})}
	}
	runAll(t, home, signinNow, f())
	if rows := openCards(cardRows(t, home, signinNow)); len(rows) != 1 {
		t.Fatalf("positive control: no open card: %+v", rows)
	}
	dir := t.TempDir()
	testutil.Write(t, filepath.Join(dir, ".claude.json"), `{"oauthAccount":{"accountUuid":"uuid-listed-test"}}`)
	testutil.Write(t, filepath.Join(home, "accounts.toml"), "[[account]]\nname = \"listed\"\nplan = \"max\"\ndirs = [\""+dir+"\"]\n")
	runAll(t, home, signinNow.Add(5*time.Minute), f())
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 || rows[0].State != ownerqueue.Answered || !strings.Contains(rows[0].Answer, "no longer watched") {
		t.Fatalf("the off-list account's card stays open: %+v", rows)
	}
}

// review 3 of 3b7f5106, P2: a card of an account no longer in Accounts is closed.
func TestSigninCardOfADroppedAccountCloses(t *testing.T) {
	old := Accounts
	a := withCardAccount(t)
	home := cardHome(t)
	runSignin(t, home, signinNow, map[string]string{a.Name: "ends-soon.json"})
	if rows := openCards(cardRows(t, home, signinNow)); len(rows) != 1 {
		t.Fatalf("positive control: no open card: %+v", rows)
	}
	Accounts = old
	runSignin(t, home, signinNow.Add(5*time.Minute), nil)
	rows := cardRows(t, home, signinNow)
	if len(rows) != 1 || rows[0].State != ownerqueue.Answered || rows[0].Answer != "account no longer watched" {
		t.Fatalf("the dropped account's card stays open: %+v", rows)
	}
}

// review 3 of 3b7f5106, P3: the wake to Crius names the open card, so Crius posts no second NEED-OWNER.
func TestSigninWakeNamesTheOpenCard(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	got := runSignin(t, home, signinNow, map[string]string{a.Name: "ends-soon.json"})
	if len(got) != 1 || !strings.HasSuffix(got[0], "; owner queue card q1 is open") {
		t.Fatalf("WARN wake: %q", got)
	}
	got = runSignin(t, home, signinNow.Add(time.Hour), map[string]string{a.Name: "ended.json"})
	if len(got) != 1 || !strings.HasSuffix(got[0], "; owner queue card q2 is open") {
		t.Fatalf("EXPIRED wake: %q", got)
	}
}

// review 3 of 3b7f5106, P3: a queue read that gives the rows and an error (a Repeat row's tell could not be saved) still
// keeps the cards; the error is said once a day.
func TestSigninCardCarriesOnWhenListGivesRowsAndAnError(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	old := queueList
	queueList = func(home string, now time.Time) (*ownerqueue.Queue, error) {
		q, err := ownerqueue.List(home, now)
		if err != nil {
			t.Fatal(err)
		}
		return q, errors.New("tell: save failed")
	}
	t.Cleanup(func() { queueList = old })
	soon := map[string]string{a.Name: "ends-soon.json"}
	n := 0
	for _, m := range []int{0, 25, 50} {
		for _, s := range runCards(t, home, signinNow.Add(time.Duration(m)*time.Minute), soon) {
			if strings.Contains(s, "renew card") && strings.Contains(s, "tell: save failed") {
				n++
			}
		}
	}
	if rows := openCards(cardRows(t, home, signinNow)); len(rows) != 1 {
		t.Fatalf("the card was not kept: %+v", rows)
	}
	if n != 1 {
		t.Fatalf("the error was said %d times, want 1", n)
	}
}
