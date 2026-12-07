package wakewatch

import (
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

// A failed read is carded only on the second failed run in a row, as it wakes Crius; the dry run cards nothing.
func TestSigninUnreadCardWaitsForTheSecondFailure(t *testing.T) {
	a := withCardAccount(t)
	home := cardHome(t)
	down := map[string]string{a.Name: "err:exit status 69: claude not found"}
	runSignin(t, home, signinNow, down)
	if rows := cardRows(t, home, signinNow); len(rows) != 0 {
		t.Fatalf("one failed read made a card: %+v", rows)
	}
	runSignin(t, home, signinNow.Add(5*time.Minute), down)
	if rows := cardRows(t, home, signinNow); len(rows) != 1 || !strings.Contains(rows[0].Title, "acme-max7") {
		t.Fatalf("second failed read: %+v", rows)
	}
	SigninAlerts(Deps{Home: home, Now: signinNow, Login: logins(nil), Signin: reads(t, map[string]string{a.Name: "ended.json"}), Spool: spools(t, nil)})
	if rows := cardRows(t, home, signinNow); len(rows) != 1 {
		t.Fatalf("the dry run changed the queue: %+v", rows)
	}
}
