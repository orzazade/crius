package wakewatch

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
)

// The Falcon hub's GET /sources (SourceHealthWire) as it read on 2026-12-11: mail's polls failed for 16 days on an MFA
// sign-in, every failed run only a followup nobody read.
const (
	falconMailFails = `{"sources":[
{"source":"mail","as_of":"2026-11-25T08:00:00.000Z","stale":true,"cadence":"30m","seen":true,"failing":true,"failing_cause":"poll_failed",
 "reason":"ops-connector-health: poll-mail poll failed — Graph auth failed: invalid_grant: AADSTS50076: you must use multi-factor authentication","configured":true},
{"source":"ado","as_of":"2026-11-15T23:40:00.000Z","stale":false,"cadence":"30m","seen":true,"failing":false,"failing_cause":null,"reason":null,"configured":true}]}`
	falconAllOK = `{"sources":[
{"source":"mail","as_of":"2026-11-15T23:50:00.000Z","stale":false,"cadence":"30m","seen":true,"failing":false,"failing_cause":null,"reason":null,"configured":true},
{"source":"ado","as_of":"2026-11-15T23:40:00.000Z","stale":false,"cadence":"30m","seen":true,"failing":false,"failing_cause":null,"reason":null,"configured":true}]}`
)

const mailRenew = `cd ~/Projects/scifi/falcon && T=~/.secrets/falcon_mail_token.json FALCON_MAIL_TOKEN_FILE=$T FALCON_MAIL_CLIENT_ID=$(jq -r .client_id $T) FALCON_MAIL_TENANT=$(jq -r .tenant $T) bun plugin/scripts/setup-mail-auth.ts`

// runFalcon is one wakewatch run with the hub's /sources giving body (or err); it gives the texts sent that name Falcon.
func runFalcon(t *testing.T, home string, now time.Time, body string, err error) []string {
	t.Helper()
	f := &fake{falcon: func() ([]byte, error) { return []byte(body), err }}
	if err := Run(f.deps(home, now)); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range f.sent {
		if strings.Contains(s, "Falcon") {
			out = append(out, s)
		}
	}
	return out
}

// falconRows gives the owner-queue cards wakewatch keeps for Falcon's sources.
func falconRows(t *testing.T, home string, now time.Time) []ownerqueue.Row {
	t.Helper()
	var out []ownerqueue.Row
	for _, r := range cardRows(t, home, now) {
		if strings.Contains(r.Title, "Falcon") {
			out = append(out, r)
		}
	}
	return out
}

// A Falcon source whose polls all failed (the last one failed and no poll brought data for the hub's stale span) is one
// owner-queue card with the renew step; the same input again, the same day and the next, makes no second card (the
// account sweep of the sign-in cards does not close it either).
func TestFalconSourceThatCannotSignInIsOneOwnerQueueCard(t *testing.T) {
	home := cardHome(t)
	got := runFalcon(t, home, signinNow, falconMailFails, nil)
	rows := falconRows(t, home, signinNow)
	if len(rows) != 1 {
		t.Fatalf("want 1 owner queue card for Falcon mail, got %d: %+v (sent %q)", len(rows), rows, got)
	}
	r := rows[0]
	if r.State != ownerqueue.Open || !strings.Contains(r.Title, "mail") || r.Do != mailRenew ||
		!strings.Contains(r.Why, "AADSTS50076") || !strings.Contains(r.Why, "2026-11-25") {
		t.Fatalf("card: %+v", r)
	}
	if len(got) != 1 || !strings.Contains(got[0], "FAILING") || !strings.Contains(got[0], "owner queue card "+r.ID) {
		t.Fatalf("Crius was not told once, naming the card: %q", got)
	}
	for _, at := range []time.Duration{time.Minute, 5 * time.Minute, time.Hour, 24 * time.Hour} {
		runFalcon(t, home, signinNow.Add(at), falconMailFails, nil)
		if rows := falconRows(t, home, signinNow.Add(at)); len(rows) != 1 || rows[0].State != ownerqueue.Open {
			t.Fatalf("after %v: want the one card still open, got %+v", at, rows)
		}
	}
}

// The source working again closes its card.
func TestFalconSourceWorkingAgainClosesItsCard(t *testing.T) {
	home := cardHome(t)
	runFalcon(t, home, signinNow, falconMailFails, nil)
	runFalcon(t, home, signinNow.Add(time.Hour), falconAllOK, nil)
	rows := falconRows(t, home, signinNow.Add(time.Hour))
	if len(rows) != 1 || rows[0].State != ownerqueue.Answered || !strings.Contains(rows[0].Answer, "work again") {
		t.Fatalf("mail OK again, its card is not closed: %+v", rows)
	}
}

// One failed poll with data still fresh is not a login to renew: no card.
func TestFalconSourceFailingOnceWithFreshDataMakesNoCard(t *testing.T) {
	home := cardHome(t)
	once := strings.Replace(falconMailFails, `"stale":true`, `"stale":false`, 1)
	runFalcon(t, home, signinNow, once, nil)
	if rows := falconRows(t, home, signinNow); len(rows) != 0 {
		t.Fatalf("one failed poll made a card: %+v", rows)
	}
}

// The hub not read (unreachable, token missing, a body that is not the sources list) is not known: an UNREAD line to
// Crius on the second failed read in a row, never "OK", and no card opened or closed.
func TestFalconHubNotReadIsUnreadAndTouchesNoCard(t *testing.T) {
	down := errors.New("dial tcp: lookup falcon.scifilab.space: no such host")
	fresh := cardHome(t)
	for i := range 3 {
		got := runFalcon(t, fresh, signinNow.Add(time.Duration(i)*time.Minute), "", down)
		if i == 1 && (len(got) != 1 || !strings.Contains(got[0], "UNREAD") || !strings.Contains(got[0], "no such host")) {
			t.Fatalf("second failed hub read in a row did not wake Crius with UNREAD: %q", got)
		}
	}
	if rows := falconRows(t, fresh, signinNow); len(rows) != 0 {
		t.Fatalf("a hub not read opened a card: %+v", rows)
	}
	home := cardHome(t)
	runFalcon(t, home, signinNow, falconMailFails, nil)
	for i, read := range []struct {
		body string
		err  error
	}{{"", down}, {"", down}, {`{"sources":[]}`, nil}, {`<html>502</html>`, nil}} {
		at := signinNow.Add(time.Duration(i+1) * time.Hour)
		runFalcon(t, home, at, read.body, read.err)
		rows := falconRows(t, home, at)
		if len(rows) != 1 || rows[0].State != ownerqueue.Open {
			t.Fatalf("read %d (%q %v): a hub not read changed the card: %+v", i, read.body, read.err, rows)
		}
	}
}

// falconOK is a hub read where every source works.
func falconOK() ([]byte, error) { return []byte(falconAllOK), nil }
