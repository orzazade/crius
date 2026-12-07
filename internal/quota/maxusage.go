package quota

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
// reset ahead of now: a reply without them measured nothing.
func ParseMaxUsage(body []byte, now time.Time) (MaxRead, error) {
	type win struct {
		Util   *float64 `json:"utilization"`
		Resets *string  `json:"resets_at"`
	}
	var r struct {
		Seven *win `json:"seven_day"`
		Five  *win `json:"five_hour"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return MaxRead{}, errors.New("usage reply is not a JSON object")
	}
	if r.Seven == nil || r.Seven.Util == nil || r.Seven.Resets == nil {
		return MaxRead{}, errors.New("no seven-day share in the usage reply")
	}
	reset, err := time.Parse(time.RFC3339, *r.Seven.Resets)
	switch {
	case err != nil:
		return MaxRead{}, fmt.Errorf("seven-day reset %q is not a time", *r.Seven.Resets)
	case !reset.After(now):
		return MaxRead{}, fmt.Errorf("seven-day reset %s is already past", reset.UTC().Format(time.RFC3339))
	case *r.Seven.Util < 0 || *r.Seven.Util > 100:
		return MaxRead{}, fmt.Errorf("seven-day share %v is not a percentage", *r.Seven.Util)
	}
	m := MaxRead{SevenPct: *r.Seven.Util, SevenReset: reset.Truncate(time.Second)}
	if r.Five != nil && r.Five.Util != nil && r.Five.Resets != nil {
		if fr, err := time.Parse(time.RFC3339, *r.Five.Resets); err == nil && *r.Five.Util >= 0 && *r.Five.Util <= 100 {
			fr = fr.Truncate(time.Second)
			m.FivePct, m.FiveReset = r.Five.Util, &fr
		}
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
)

// ReadMaxDir reads login's shares live through config folder dir: the keychain item Claude Code keeps for the folder
// (CLAUDE_CONFIG_DIR=dir), and for the default folder ~/.claude also the one it keeps with no CLAUDE_CONFIG_DIR. The
// reply does not say whose share it is, so an item is read only when the .claude.json written with it (dir's own, or
// ~/.claude.json for the default item) names login: a sign-in of another login is never filed as this one. Each try is
// bounded by MaxBudget.
func ReadMaxDir(dir, login string, now time.Time) (MaxRead, error) {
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
