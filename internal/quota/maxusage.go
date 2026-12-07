package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A Max login's weekly share needs no session to be read (12-07 05:09: from 04:09 no statusline rendered and T3 logged
// no rate_limit_event, so the PAUSE guard was blind while headless runs spent max1). The usage endpoint Claude Code's
// /usage reads (UsageURL) answers with each login's seven-day and five-hour shares; crius-ingest reads it for every Max
// row with that row's own Claude Code sign-in from the keychain, read-only, and files the answer as a quota sample of
// the row's login (kind UsageKind). It runs no model and spends nothing. An expired or missing sign-in is said, never
// renewed and never read as 0%. utilization is a percent (live 12-07: 97.0 and 45.0, as /usage shows them).
//
// Known gap (round 2 review): a folder no Claude run used for hours has an expired access token, so its login is not
// read and a session on no known login leaves the guard blind again, as before this read. Renewing it would write the
// keychain, which crius never does.

// UsageKind is the sample_kind of a sample read from the usage endpoint.
const UsageKind = "usage"

// MaxRead is one Max login's shares as the usage endpoint gives them. FivePct and FiveReset are nil when the reply has
// no five-hour window (none open).
type MaxRead struct {
	SevenPct   float64
	SevenReset time.Time
	FivePct    *float64
	FiveReset  *time.Time
}

// ParseMaxUsage reads a usage endpoint reply of a Max login. The seven-day share and its reset must be there and the
// reset ahead of now: a reply without them measured nothing. Every other seven-day window (seven_day_opus,
// seven_day_sonnet, any seven_day_*) counts too: a model window at its limit stops the login's work, so the share is the
// highest open one, with its reset. A share over 100 is a login past its limit: 100. Below 0 is no share.
func ParseMaxUsage(body []byte, now time.Time) (MaxRead, error) {
	type win struct {
		Util   *float64 `json:"utilization"`
		Resets *string  `json:"resets_at"`
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return MaxRead{}, errors.New("usage reply is not a JSON object")
	}
	// window reads one window: ok false when it is not one (null, or an object of other fields).
	window := func(key string) (pct float64, reset time.Time, ok bool, err error) {
		var w *win
		if json.Unmarshal(top[key], &w) != nil || w == nil || w.Util == nil && w.Resets == nil {
			return 0, time.Time{}, false, nil
		}
		if w.Util == nil || w.Resets == nil {
			return 0, time.Time{}, false, fmt.Errorf("%s in the usage reply has no share or no reset", key)
		}
		if reset, err = time.Parse(time.RFC3339, *w.Resets); err != nil {
			return 0, time.Time{}, false, fmt.Errorf("%s reset %q is not a time", key, *w.Resets)
		}
		if *w.Util < 0 {
			return 0, time.Time{}, false, fmt.Errorf("%s share %v is not a percentage", key, *w.Util)
		}
		return math.Min(*w.Util, 100), reset.Truncate(time.Second), true, nil
	}
	pct, reset, ok, err := window("seven_day")
	switch {
	case err != nil:
		return MaxRead{}, err
	case !ok:
		return MaxRead{}, errors.New("no seven-day share in the usage reply")
	case !reset.After(now):
		return MaxRead{}, fmt.Errorf("seven-day reset %s is already past", reset.UTC().Format(time.RFC3339))
	}
	m := MaxRead{SevenPct: pct, SevenReset: reset}
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !strings.HasPrefix(k, "seven_day_") {
			continue
		}
		p, r, ok, err := window(k)
		if err != nil {
			return MaxRead{}, err
		}
		if ok && r.After(now) && p > m.SevenPct {
			m.SevenPct, m.SevenReset = p, r
		}
	}
	if p, r, ok, err := window("five_hour"); err == nil && ok {
		m.FivePct, m.FiveReset = &p, &r
	}
	return m, nil
}

// ReadMaxUsage reads a Max login's shares with the sign-in login returns (Claude Code's keychain item) through get.
func ReadMaxUsage(login func() ([]byte, error), get func(token string) (int, []byte, error), now time.Time) (MaxRead, error) {
	b, err := login()
	if errors.Is(err, ErrNoLogin) {
		return MaxRead{}, errors.New("no sign-in in the keychain")
	} else if err != nil {
		return MaxRead{}, fmt.Errorf("sign-in: %w", err)
	}
	var c struct {
		OAuth struct {
			Token   string `json:"accessToken"`
			Expires int64  `json:"expiresAt"` // ms
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(b, &c) != nil {
		return MaxRead{}, errors.New("sign-in is not JSON")
	}
	if c.OAuth.Token == "" {
		return MaxRead{}, errors.New("sign-in has no access token")
	}
	if exp := time.UnixMilli(c.OAuth.Expires); c.OAuth.Expires != 0 && !exp.After(now) {
		return MaxRead{}, fmt.Errorf("sign-in expired %s; a Claude session of the folder renews it", day(exp))
	}
	code, body, err := get(c.OAuth.Token)
	switch {
	case err != nil:
		return MaxRead{}, fmt.Errorf("usage endpoint: %w", err)
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return MaxRead{}, fmt.Errorf("sign-in rejected (HTTP %d)", code)
	case code != http.StatusOK:
		return MaxRead{}, fmt.Errorf("usage endpoint HTTP %d", code)
	}
	return ParseMaxUsage(body, now)
}

// MaxBudget bounds one folder's read (keychain and endpoint).
const MaxBudget = 5 * time.Second

// The keychain and the endpoint ReadMaxDir reads through (tests replace them).
var (
	maxKeychain = keychainItem
	maxGet      = UsageGet
	securityRun = runSecurity
)

// ReadMaxDir reads login's shares live through config folder dir: the keychain item Claude Code keeps for the folder
// (CLAUDE_CONFIG_DIR=dir), and for the default folder ~/.claude also the one it keeps with no CLAUDE_CONFIG_DIR. The
// reply does not say whose share it is, so an item is read only when the .claude.json written with it (dir's own, or
// ~/.claude.json for the default item) names login: a sign-in of another login is never filed as this one. Each try is
// bounded by MaxBudget.
func ReadMaxDir(dir, login string, now time.Time) (MaxRead, error) {
	if err := keychainOpen(); err != nil {
		return MaxRead{}, err
	}
	type item struct{ service, signIn string }
	items := []item{{keychainService(dir), filepath.Join(dir, ".claude.json")}}
	if h, err := os.UserHomeDir(); err == nil && samePath(dir) == samePath(filepath.Join(h, ".claude")) {
		items = append(items, item{"Claude Code-credentials", filepath.Join(h, ".claude.json")})
	}
	var errs []string
	for _, it := range items {
		if l, err := loginOfFile(it.signIn); err != nil || l != login {
			errs = append(errs, fmt.Sprintf("%s does not name the row's login", it.signIn))
			continue
		}
		type res struct {
			m   MaxRead
			err error
		}
		ch := make(chan res, 1)
		go func() {
			m, err := ReadMaxUsage(maxKeychain(it.service), maxGet, now)
			ch <- res{m, err}
		}()
		select {
		case r := <-ch:
			if r.err == nil {
				return r.m, nil
			}
			errs = append(errs, r.err.Error())
		case <-time.After(MaxBudget):
			errs = append(errs, fmt.Sprintf("the read took over %v", MaxBudget))
		}
	}
	return MaxRead{}, errors.New(strings.Join(errs, "; "))
}

// runSecurity runs the security tool with args, bounded by MaxBudget.
func runSecurity(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), MaxBudget)
	defer cancel()
	return exec.CommandContext(ctx, "security", args...).Output()
}

// keychainOpen says whether the default keychain (where Claude Code keeps its sign-ins) is unlocked. A read from a
// locked keychain would pop a password dialog on the owner's screen every 10 min; show-keychain-info fails at once on a
// locked one, with no dialog (tried on a test keychain 12-07: exit 152), so the read is skipped with this reason.
// security has no flag that forbids a dialog. An item whose access list does not trust security would still ask: that
// read blocks, and MaxBudget kills it (live 12-07: every Max item answered in under 2 s, no dialog).
func keychainOpen() error {
	out, err := securityRun("default-keychain")
	if err != nil {
		return fmt.Errorf("no default keychain: %v", err)
	}
	path := strings.Trim(strings.TrimSpace(string(out)), `"`)
	if path == "" {
		return errors.New("no default keychain")
	}
	if _, err := securityRun("show-keychain-info", path); err != nil {
		return fmt.Errorf("the keychain is locked or not readable (%v): not read, so no dialog asks for its password", err)
	}
	return nil
}
