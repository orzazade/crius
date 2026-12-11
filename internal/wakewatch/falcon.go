package wakewatch

// Falcon's sign-ins, in the sign-in watch. Falcon (the owner's agent) polls mail, calendar and Azure DevOps with its own
// sign-ins; from 11-25 to 12-11 every mail and calendar poll failed on a Graph sign-in that needed MFA, and each failed
// run only left a followup nobody read. Each run reads the Falcon hub's GET /sources (with Crius's own hub token; the
// hub's view of each poll source) and keeps one owner-queue card per source whose polls all fail, with the step that
// renews its sign-in.
//
// A source fails when its newest poll failed in the source's own run (failing_cause poll_failed, not a poll no daemon
// took) and no poll brought data for the hub's stale span (four cadences: the last polls all failed). One failed poll
// with data still fresh waits. The key is the hub's own structural flags, never the text of one error. A source that
// works (newest poll not failed, data fresh) closes its card; so does one no longer set up or no longer polled. A source
// with old data and no failed poll to blame (no daemon took it, a poll still running) is UNKNOWN: said to Crius once a
// day, no card opened or closed. The hub not read (unreachable, the token file missing, a body that is not the list) is
// UNREAD, said on the second failed read in a row as the other reads of this watch, never OK, and no card opened or closed.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orzazade/crius/internal/ownerqueue"
)

// FalconSource is one row of the hub's GET /sources (SourceHealthWire in Falcon's packages/shared/src/wire.ts).
type FalconSource struct {
	Source       string  `json:"source"`
	AsOf         string  `json:"as_of"` // the newest poll that brought data; the epoch when none ever did
	Seen         bool    `json:"seen"`  // a poll ever brought data
	Stale        bool    `json:"stale"`
	Failing      bool    `json:"failing"`       // the newest poll failed
	FailingCause *string `json:"failing_cause"` // poll_failed (the source's own run) or unclaimed (no daemon took it)
	Reason       *string `json:"reason"`        // the failed run's first followup
	Configured   *bool   `json:"configured"`    // false: not set up on its daemon's side; nil: not reported
}

// The states of a Falcon source this watch acts on.
const (
	FalconOK      = "OK"
	FalconFailing = "FAILING"
	FalconUnknown = "UNKNOWN"
	falconOff     = "OFF" // not set up on its daemon's side: nothing to renew, its card closes
)

// State is the source's state, "" for a poll that failed while its data is still fresh (the next polls decide).
func (s FalconSource) State() string {
	cause := ""
	if s.FailingCause != nil {
		cause = *s.FailingCause
	}
	switch {
	case s.Configured != nil && !*s.Configured:
		return falconOff
	case s.Failing && cause == "poll_failed" && s.Stale:
		return FalconFailing
	case !s.Failing && !s.Stale:
		return FalconOK
	case s.Stale:
		return FalconUnknown
	}
	return ""
}

// ParseFalcon reads the hub's GET /sources body. A body that is not the list, or a list that names no source, is an
// error: the hub always polls some source, so an empty list is not "all fine".
func ParseFalcon(b []byte) ([]FalconSource, error) {
	var v struct {
		Sources []FalconSource `json:"sources"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("the hub's /sources is not the sources list: %v", err)
	}
	if len(v.Sources) == 0 {
		return nil, errors.New("the hub's /sources named no source")
	}
	for _, s := range v.Sources {
		if s.Source == "" {
			return nil, errors.New("the hub's /sources has a source with no name")
		}
	}
	return v.Sources, nil
}

// falconMailRenew mints a new delegated Graph token for Falcon's mail and calendar polls (one token file serves both).
const falconMailRenew = `cd ~/Projects/scifi/falcon && T=~/.secrets/falcon_mail_token.json FALCON_MAIL_TOKEN_FILE=$T FALCON_MAIL_CLIENT_ID=$(jq -r .client_id $T) FALCON_MAIL_TENANT=$(jq -r .tenant $T) bun plugin/scripts/setup-mail-auth.ts`

// FalconRenew is the step that renews a source's sign-in: mail and calendar share the Graph token; ado and pr run the
// Mac's `az` CLI (poll-ado.ts, poll-pr.ts).
func FalconRenew(source string) string {
	switch source {
	case "mail", "calendar":
		return falconMailRenew
	case "ado", "pr":
		return "az login"
	}
	return "read why on the hub's Sources page (https://falcon.scifilab.space) and renew that source's sign-in"
}

// since says how old the source's data is: "since <time>", or "ever" when no poll brought any.
func (s FalconSource) since(loc *time.Location) string {
	at, err := time.Parse(time.RFC3339, s.AsOf)
	if !s.Seen || err != nil || at.Unix() <= 0 {
		return "ever"
	}
	return "since " + at.In(loc).Format("2006-01-02 15:04")
}

// why is the hub's reason, cut to a line.
func (s FalconSource) why() string {
	if s.Reason == nil || strings.TrimSpace(*s.Reason) == "" {
		return "the hub gives no reason"
	}
	r := strings.Join(strings.Fields(*s.Reason), " ")
	if len(r) > 300 {
		r = r[:300] + "…"
	}
	return r
}

// falconCardHead is the title of a source's card; the queue's rows are matched by it (falconCardSource).
const falconCardHead, falconCardTail = "Falcon's ", " polls fail: renew its sign-in"

// falconCardSource gives the source a Falcon card is for.
func falconCardSource(row ownerqueue.Row) (string, bool) {
	if row.From != cardFrom || !strings.HasPrefix(row.Title, falconCardHead) || !strings.HasSuffix(row.Title, falconCardTail) {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(row.Title, falconCardHead), falconCardTail), true
}

func (s FalconSource) card(loc *time.Location) ownerqueue.Row {
	return ownerqueue.Row{From: cardFrom, Title: falconCardHead + s.Source + falconCardTail, Do: FalconRenew(s.Source),
		Why: "Falcon has had no " + s.Source + " data " + s.since(loc) + ": its polls all fail (" + s.why() + ")"}
}

// falconSeen is what one run read of Falcon. read is false when the hub was not read: no card is opened or closed. due
// are the failing sources, fine the sources whose card closes (with why), named every source the hub listed.
type falconSeen struct {
	read  bool
	due   []FalconSource
	fine  map[string]string
	named map[string]bool
}

// falconAlerts reads the hub and raises the alerts of signinAlerts for it: raise and failed are signinAlerts' own.
func falconAlerts(d Deps, raise func(key, text string), failed func(key string) string) falconSeen {
	b, err := d.Falcon()
	var src []FalconSource
	if err == nil {
		src, err = ParseFalcon(b)
	}
	if err != nil {
		if n := failed("falcon:hub"); n != "" {
			raise("falcon:UNREAD", "Falcon sources UNREAD"+n+": "+err.Error()+"; whether Falcon's mail, calendar and ADO polls "+
				"can sign in is not known. Check by hand: the falcon-crius MCP tool for sources, or https://falcon.scifilab.space")
		}
		return falconSeen{}
	}
	loc := d.Now.Location()
	seen := falconSeen{read: true, fine: map[string]string{}, named: map[string]bool{}}
	for _, s := range src {
		seen.named[s.Source] = true
		switch s.State() {
		case falconOff:
			seen.fine[s.Source] = "Falcon's " + s.Source + " is not set up any more: nothing to renew"
		case FalconOK:
			seen.fine[s.Source] = "Falcon's " + s.Source + " polls work again"
		case FalconFailing:
			seen.due = append(seen.due, s)
			raise("falcon:"+s.Source+":"+FalconFailing, "Falcon "+s.Source+" FAILING: no "+s.Source+" data "+s.since(loc)+
				", its polls all fail ("+s.why()+"). Renew: "+FalconRenew(s.Source))
		case FalconUnknown:
			raise("falcon:"+s.Source+":"+FalconUnknown, "Falcon "+s.Source+" UNKNOWN: no "+s.Source+" data "+s.since(loc)+
				" and no failed poll of its own to blame ("+s.why()+"); whether its sign-in works is not known")
		}
	}
	return seen
}

// falconCards keeps one owner-queue card per failing Falcon source, as signinCards does for the accounts (it is called
// from there with the queue it read): a source that works, is not set up or is no longer polled has its open card
// closed; a failing one keeps its open card or gets one, unless the owner answered its card while it still fails.
// opened is the open card of each failing source's alert key.
func falconCards(d Deps, st *state, q *ownerqueue.Queue, fal falconSeen, opened map[string]string) error {
	if !fal.read {
		return nil
	}
	open := map[string]string{}
	for _, c := range q.Rows {
		src, ok := falconCardSource(c)
		if !ok || c.State != ownerqueue.Open {
			continue
		}
		why, done := fal.fine[src]
		if !fal.named[src] {
			why, done = "Falcon no longer polls "+src, true
		}
		if !done {
			open[src] = c.ID
			continue
		}
		if err := closeCard(d, c.ID, why); err != nil {
			return err
		}
	}
	for src := range fal.fine {
		delete(st.SigninCards, "falcon:"+src)
	}
	for _, s := range fal.due {
		key, alert := "falcon:"+s.Source, "falcon:"+s.Source+":"+FalconFailing
		if id := open[s.Source]; id != "" {
			st.SigninCards[key] = signCard{FalconFailing, id}
			opened[alert] = id
			continue
		}
		if c, ok := st.SigninCards[key]; ok && c.State == FalconFailing {
			continue // answered by the owner while it still fails
		}
		id, err := ownerqueue.Add(d.Home, d.Now, s.card(d.Now.Location()))
		if err != nil {
			return err
		}
		st.SigninCards[key] = signCard{FalconFailing, id}
		opened[alert] = id
	}
	return nil
}

// isFalcon says row is a Falcon source's card (the account sweep of signinCards leaves it to falconCards).
func isFalcon(row ownerqueue.Row) bool {
	_, ok := falconCardSource(row)
	return ok
}
