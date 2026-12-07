package quota

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The usage reply of a Max login, in the shape the endpoint gives (12-07): the shares under seven_day and five_hour,
// other keys beside them. Every value is made up.
const maxReply = `{"five_hour":{"utilization":12.0,"resets_at":"2026-10-16T14:00:00.5+00:00"},` +
	`"seven_day":{"utilization":97.0,"utilization_precise":96.4,"resets_at":"2026-10-19T22:00:00.134534+00:00",` +
	`"limit_dollars":null,"used_dollars":null},"seven_day_opus":null,"extra_usage":{"is_enabled":false}}`

var mNow = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)

func TestAMaxUsageReplyGivesTheLoginsShares(t *testing.T) {
	m, err := ParseMaxUsage([]byte(maxReply), mNow)
	if err != nil {
		t.Fatal(err)
	}
	if m.SevenPct != 97 || !m.SevenReset.Equal(time.Date(2026, 10, 19, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("seven-day %v reset %v, want 97 at 10-19 22:00:00", m.SevenPct, m.SevenReset)
	}
	if m.FivePct == nil || *m.FivePct != 12 || m.FiveReset == nil || m.FiveReset.Unix() != time.Date(2026, 10, 16, 14, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("five-hour %v %v, want 12 at 14:00", m.FivePct, m.FiveReset)
	}
	// No five-hour window open: none, never 0%.
	m, err = ParseMaxUsage([]byte(strings.Replace(maxReply, `{"utilization":12.0,"resets_at":"2026-10-16T14:00:00.5+00:00"}`, "null", 1)), mNow)
	if err != nil || m.FivePct != nil {
		t.Errorf("five-hour null: %v %v, want no five-hour share", m.FivePct, err)
	}
}

// A reply that measured no weekly share is an error, never 0%.
func TestAMaxUsageReplyWithoutAWeeklyShareIsNoReading(t *testing.T) {
	for name, body := range map[string]string{
		"not json":       "<html>",
		"no seven_day":   `{"five_hour":null}`,
		"seven_day null": `{"seven_day":null}`,
		"no reset":       `{"seven_day":{"utilization":5}}`,
		"past reset":     `{"seven_day":{"utilization":5,"resets_at":"2026-10-16T11:00:00Z"}}`,
		"not a share":    `{"seven_day":{"utilization":-5,"resets_at":"2026-10-19T22:00:00Z"}}`,
	} {
		if _, err := ParseMaxUsage([]byte(body), mNow); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// The read never renews a sign-in: an expired one, a missing one and a rejected one are said.
func TestAMaxUsageReadSaysWhyItCannotRead(t *testing.T) {
	login := func(s string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(s), err }
	}
	ok := func(string) (int, []byte, error) { return 200, []byte(maxReply), nil }
	called := false
	never := func(string) (int, []byte, error) { called = true; return 200, []byte(maxReply), nil }
	exp := mNow.Add(-time.Minute).UnixMilli()
	for _, c := range []struct {
		name  string
		login func() ([]byte, error)
		get   func(string) (int, []byte, error)
		want  string
	}{
		{"no item", login("", ErrNoLogin), never, "no sign-in in the keychain"},
		{"expired", login(`{"claudeAiOauth":{"accessToken":"x","expiresAt":`+itoa(exp)+`}}`, nil), never, "sign-in expired"},
		{"rejected", login(`{"claudeAiOauth":{"accessToken":"x"}}`, nil), func(string) (int, []byte, error) { return 401, nil, nil }, "sign-in rejected (HTTP 401)"},
	} {
		called = false
		if _, err := ReadMaxUsage(c.login, c.get, mNow); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if called {
			t.Errorf("%s: the endpoint was asked", c.name)
		}
	}
	if m, err := ReadMaxUsage(login(`{"claudeAiOauth":{"accessToken":"x","expiresAt":`+itoa(mNow.Add(time.Hour).UnixMilli())+`}}`, nil), ok, mNow); err != nil || m.SevenPct != 97 {
		t.Errorf("good read: %v %v", m, err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The reply does not say whose share it is: a keychain item is read only when the .claude.json written with it names
// the row's login (review P1: the default item of ~/.claude.json signed into another login read as the row's).
func TestReadMaxDirReadsOnlyASignInOfTheRowsLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	signIn := func(path, uuid string) {
		if err := os.WriteFile(path, []byte(`{"oauthAccount":{"accountUuid":"`+uuid+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claude, other := filepath.Join(home, ".claude"), filepath.Join(home, ".claude-other")
	for _, d := range []string{claude, other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	signIn(filepath.Join(other, ".claude.json"), "u-fake-1")
	signIn(filepath.Join(home, ".claude.json"), "u-fake-2") // the default sign-in: another login
	l1, err := LoginOf(other)
	if err != nil {
		t.Fatal(err)
	}
	l2, err := LoginOf(claude)
	if err != nil || l2 == l1 {
		t.Fatalf("logins %q %q, %v", l1, l2, err)
	}
	var asked []string
	oldK, oldG := maxKeychain, maxGet
	t.Cleanup(func() { maxKeychain, maxGet = oldK, oldG })
	openKeychain(t)
	maxKeychain = func(service string) func() ([]byte, error) {
		return func() ([]byte, error) {
			asked = append(asked, service)
			return []byte(`{"claudeAiOauth":{"accessToken":"x"}}`), nil
		}
	}
	maxGet = func(string) (int, []byte, error) { return 200, []byte(maxReply), nil }
	now := mNow
	// ~/.claude has no .claude.json of its own; the default item's ~/.claude.json names l2, not l1.
	if _, err := ReadMaxDir(claude, l1, now); err == nil || len(asked) != 0 {
		t.Fatalf("~/.claude for l1: %v, asked %q; want no read", err, asked)
	}
	if m, err := ReadMaxDir(claude, l2, now); err != nil || m.SevenPct != 97 || len(asked) != 1 || asked[0] != "Claude Code-credentials" {
		t.Fatalf("~/.claude for l2: %v %v, asked %q; want the default item read", m, err, asked)
	}
	asked = nil
	if _, err := ReadMaxDir(other, l2, now); err == nil || len(asked) != 0 {
		t.Fatalf("a folder of l1 for l2: %v, asked %q; want no read", err, asked)
	}
	if _, err := ReadMaxDir(other, l1, now); err != nil || len(asked) != 1 || asked[0] != keychainService(other) {
		t.Fatalf("a folder of l1 for l1: %v, asked %q; want its own item read", err, asked)
	}
}

// A seven-day share over 100 is a login at its limit: 100, never refused (Lead review). Below 0 is no share.
func TestASevenDayShareOver100IsClampedTo100(t *testing.T) {
	m, err := ParseMaxUsage([]byte(`{"seven_day":{"utilization":104.5,"resets_at":"2026-10-19T22:00:00Z"}}`), mNow)
	if err != nil || m.SevenPct != 100 {
		t.Fatalf("104.5: %v %v, want 100", m.SevenPct, err)
	}
	if _, err := ParseMaxUsage([]byte(`{"seven_day":{"utilization":-1,"resets_at":"2026-10-19T22:00:00Z"}}`), mNow); err == nil {
		t.Fatal("-1: want an error")
	}
}

// Every seven-day window counts (seven_day_opus, seven_day_sonnet, any seven_day_*): the highest is the login's share,
// as a model window at its limit stops that login's work (Lead review).
func TestTheHighestSevenDayWindowIsTheShare(t *testing.T) {
	body := `{"seven_day":{"utilization":40,"resets_at":"2026-10-19T22:00:00Z"},` +
		`"seven_day_opus":{"utilization":88,"resets_at":"2026-10-19T22:00:00Z"},` +
		`"seven_day_sonnet":{"utilization":12,"resets_at":"2026-10-19T22:00:00Z"},` +
		`"seven_day_cowork":null,"seven_day_breakdown":{"x":1},"seven_day_new":{"utilization":91,"resets_at":"2026-10-20T22:00:00Z"}}`
	m, err := ParseMaxUsage([]byte(body), mNow)
	if err != nil || m.SevenPct != 91 || !m.SevenReset.Equal(time.Date(2026, 10, 20, 22, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v at %v, %v; want 91 at 10-20 22:00", m.SevenPct, m.SevenReset, err)
	}
}

// The read runs every 10 min from launchd and must never pop a dialog on the owner's screen: a locked keychain would ask
// for its password, so the read first asks whether the default keychain is open (show-keychain-info fails at once,
// without a dialog, on a locked one) and skips with a reason when it is not (Lead review).
func TestALockedKeychainIsSkippedWithoutAsking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"u-fake-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	login, _ := LoginOf(dir)
	var ran [][]string
	oldS, oldK, oldG := securityRun, maxKeychain, maxGet
	t.Cleanup(func() { securityRun, maxKeychain, maxGet = oldS, oldK, oldG })
	locked := true
	securityRun = func(args ...string) ([]byte, error) {
		ran = append(ran, args)
		switch {
		case len(args) == 1 && args[0] == "default-keychain":
			return []byte(`    "/fake/login.keychain-db"` + "\n"), nil
		case len(args) == 2 && args[0] == "show-keychain-info" && args[1] == "/fake/login.keychain-db":
			if locked {
				return nil, errors.New("exit status 152")
			}
			return []byte("Keychain ... no-timeout\n"), nil
		}
		return nil, fmt.Errorf("unexpected security %q", args)
	}
	asked := 0
	maxKeychain = func(string) func() ([]byte, error) {
		return func() ([]byte, error) { asked++; return []byte(`{"claudeAiOauth":{"accessToken":"x"}}`), nil }
	}
	maxGet = func(string) (int, []byte, error) { return 200, []byte(maxReply), nil }
	if _, err := ReadMaxDir(dir, login, mNow); err == nil || !strings.Contains(err.Error(), "keychain is locked") || asked != 0 {
		t.Fatalf("locked: %v, items read %d; want a skip naming the locked keychain and no item read", err, asked)
	}
	locked = false
	if m, err := ReadMaxDir(dir, login, mNow); err != nil || m.SevenPct != 97 || asked != 1 {
		t.Fatalf("open: %v %v, items read %d", m, err, asked)
	}
	if len(ran) < 2 || ran[0][0] != "default-keychain" || ran[1][0] != "show-keychain-info" {
		t.Errorf("security calls %q", ran)
	}
}

// openKeychain fakes an unlocked default keychain: no test runs the real security tool.
func openKeychain(t *testing.T) {
	old := securityRun
	t.Cleanup(func() { securityRun = old })
	securityRun = func(args ...string) ([]byte, error) {
		if len(args) == 1 && args[0] == "default-keychain" {
			return []byte(`"/fake/login.keychain-db"`), nil
		}
		return nil, nil
	}
}
