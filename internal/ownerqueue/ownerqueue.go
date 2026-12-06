// Package ownerqueue is the one list of what waits on the owner (owner 10-30: "visually I lose what you expect from
// me"): home/state/owner-queue.jsonl, one JSON row per item, oldest first. The owner-queue mod draws it beside the Crius
// chat and crius-queue adds, answers and lists rows.
//
// Every NEED-OWNER line on a bus log (home/bus/*.log) is a row by itself: each read of the queue first reads what the
// logs gained since the last read (sync), so an empty list means nothing waits on the owner, never that Crius forgot to
// write a row. A line from Crius (DECISION, INFO, OWNER or ANSWER) whose text opens with "[queue qN]" answers row qN (a
// tag further on is a quote and answers nothing), also a GOAL row its lead withdrew; a NEED-OWNER line with the tag is the row Crius already added. Lines
// dated before the queue's start (init) are history.
//
// A NEED-OWNER text may carry its parts as "why: …", "unblocks: …" (or "blocks: …") and "options: A | B"; the rest is
// what to do, and its first clause the title.
//
// The asker clears its own row: a DONE or INFO line from the row's project whose text opens with "[queue qN]" closes qN
// as withdrawn, its text the reason. A NEED-OWNER or GOAL ask the owner answered before (same project, same question
// after norm) opens no row: it is kept as a Repeat and Crius posts the earlier answer to the asker (tell). Card marks a
// row a Crius T3 session showed as a card, so none is asked twice.
//
// Every read and write holds an OS lock (home/state/owner-queue.lock) and replaces the file whole, so a pane, the CLI
// and Crius never lose each other's rows.
package ownerqueue

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/orzazade/crius/internal/store"
)

const (
	Open      = "open"
	Answered  = "answered"
	Withdrawn = "withdrawn" // a GOAL row whose lead no longer asks it, or a row its asker cleared: no owner decision
	Repeat    = "repeat"    // a question the owner answered already: never opened, the asker was told the answer
	stamp     = "2006-01-02T15:04"
)

var (
	tagRe = regexp.MustCompile(`\[queue (q\d+)\]`)
	// "[- ]2026-10-30T13:40 TYPE sender -> to — text": an optional list mark and date (T or space), then HH:MM.
	headRe = regexp.MustCompile(`^(?:[-*] )?(?:(\d{4}-\d\d-\d\d)[T ])?(\d\d:\d\d)(Z?) ([A-Z][A-Z-]*) (\S+)(?: (?:->|→) ([^—]*?))?(?: — (.*))?$`)
	partRe = regexp.MustCompile(`(?i)(?:^|[\s.;,])(why|unblocks|blocks|options):\s*`)
	// Crius's own senders: a line from them may answer a row.
	crius      = map[string]bool{"crius": true, "crius:lead": true}
	answerType = map[string]bool{"DECISION": true, "INFO": true, "OWNER": true, "ANSWER": true}
)

// Row is one item. Log and Line name the bus line it came from ("" for a row Crius added with Add); a row from a
// lead's GOAL block has Goal set to the lead and Line to the text it asked; a row from a lead's screen has Screen set
// to the lead and Line to the screen it was read from (SyncScreens).
type Row struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Do         string   `json:"do,omitempty"`
	Why        string   `json:"why,omitempty"`
	Unblocks   string   `json:"unblocks,omitempty"`
	Options    []string `json:"options,omitempty"`
	From       string   `json:"from"`
	Opened     string   `json:"opened"` // local time, 2006-01-02T15:04; "" for an undated bus line
	State      string   `json:"state"`
	Answer     string   `json:"answer,omitempty"`
	AnsweredAt string   `json:"answeredAt,omitempty"`
	AnsweredBy string   `json:"answeredBy,omitempty"`
	Detail     string   `json:"detail,omitempty"`  // what a GOAL ask points to, read in when the row opened (needref)
	Asked      string   `json:"asked,omitempty"`   // the owner's last answer that asked back: the row stays open
	AskedAt    string   `json:"askedAt,omitempty"` // when, as AnsweredAt
	Carried    bool     `json:"carried,omitempty"` // Asked came from the lead's row before this one
	Log        string   `json:"log,omitempty"`
	Line       string   `json:"line,omitempty"`
	Goal       string   `json:"goal,omitempty"`
	Screen     string   `json:"screen,omitempty"`
	RepeatOf   string   `json:"repeatOf,omitempty"` // a Repeat row: the answered row it asks again
	Told       string   `json:"told,omitempty"`     // a Repeat row: when the earlier answer was posted to the asker
	Carded     string   `json:"carded,omitempty"`   // when a Crius T3 session showed the row as a card (Card)
	Earlier    string   `json:"earlier,omitempty"`  // the owner's answer to the same question more than a day before: context, not an answer
	Block      string   `json:"block,omitempty"`    // a GOAL row: the stamp of the block it was read from
}

// GoalNeed is what one lead's GOAL block asks of the owner ("Needs owner:", RULES 3.1) that the bus has not answered;
// Text is "" when nothing waits, Stamp the block's heading (local, 2006-01-02T15:04). Unread says why the block could
// not be read. Project is the project's plain name, and Detail reads in what Text points to (Crius 10-30 16:45: q8 said
// only "the 3 questions in STATUS-2026-10-28.md section 6"); Detail runs only when a row opens, never on each list.
type GoalNeed struct {
	Lead, Text, Stamp, Unread, Project string
	Detail                             func() string
}

// noLongerAsked is the answer of a withdrawn GOAL row.
const noLongerAsked = "the GOAL block no longer asks this"

// SyncGoals keeps one row per lead whose GOAL block asks something of the owner (Crius 10-30 16:03: the pane said
// nothing waits while the goal report listed 9). read gives every lead's need; it runs under the queue's lock, so two
// reads never undo each other's rows. A row holds the text it was opened with: when the lead's text changes, or it
// asks nothing, or it is no lead any more, the open row is withdrawn by the lead, and a new text opens a new row. A row
// the owner answered with the text the block still asks stays answered. A lead whose block cannot be read keeps its
// rows as they are, and so does every lead when read gives no lead at all (a projects.toml read mid-write).
//
// A lead's ask is held, not opened, while the queue has an open bus row from its project (the ask is on show
// already), or the owner answered one after the block was written (it may be what was answered; review of the queue
// gap, P1): held names each, and the row opens once the lead writes its block again.
func SyncGoals(home string, now time.Time, read func() ([]GoalNeed, error)) (held []string, err error) {
	err = locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		needs, err := read()
		if err != nil || len(needs) == 0 {
			return err
		}
		asks, unread := map[string]string{}, map[string]bool{}
		for _, n := range needs {
			asks[n.Lead], unread[n.Lead] = n.Text, n.Unread != ""
		}
		changed := false
		// a lead's text already on show (open), or answered at a time (an answer covers the ask until the lead writes
		// its block again)
		open, answered, repeated := map[[2]string]bool{}, map[[2]string]string{}, map[[2]string]string{}
		for i := range q.Rows {
			r := &q.Rows[i]
			if r.Goal == "" {
				continue
			}
			if r.State == Open && !unread[r.Goal] && asks[r.Goal] != r.Line {
				r.State, r.Answer, r.AnsweredAt, r.AnsweredBy = Withdrawn, noLongerAsked, localStamp(now), r.Goal
				changed = true
			}
			k := [2]string{r.Goal, r.Line}
			switch r.State {
			case Open:
				open[k] = true
			case Answered:
				answered[k] = max(answered[k], r.AnsweredAt)
			case Repeat:
				repeated[k] = max(repeated[k], r.Block) // this block was answered back once; a new block may ask again
			}
		}
		for _, n := range needs {
			k := [2]string{n.Lead, n.Text}
			if n.Text == "" || n.Unread != "" || open[k] || answered[k] >= n.Stamp || repeated[k] >= n.Stamp {
				continue
			}
			if by := shown(q, from(n.Lead), n.Stamp); by != "" {
				held = append(held, n.Lead+": "+by)
				continue
			}
			r := parse(n.Text)
			r.ID, r.State, r.Opened, r.From, r.Goal, r.Line = next(q), Open, localStamp(now), from(n.Lead), n.Lead, n.Text
			if n.Project != "" {
				if r.Do == r.Title {
					r.Do = "" // the title holds it all: the CLI and pane drew Do only when it says more (review of f1c57f3)
				}
				r.Title = n.Project + ": " + r.Title
			}
			if n.Detail != nil {
				r.Detail = n.Detail()
			}
			r.Asked, r.AskedAt = askedOn(q, n.Lead)
			r.Block = n.Stamp
			r.Carried = r.Asked != ""
			markRepeat(q, &r) // asked again after the owner answered it: the lead is told the answer
			q.Rows = append(q.Rows, r)
			changed = true
		}
		if !changed {
			return nil
		}
		if err := save(home, q); err != nil {
			return err
		}
		return tell(home, now, q)
	})
	return held, err
}

// ScreenAsk is what a lead asks the owner in its own tab, with no NEED-OWNER line (Crius 10-30 17:15: marketplace asked
// A1, A2 and "go" there more than once): Key names the screen it was read from ("surface:N:<hash>"), Since when that
// screen was first seen, Project the project's plain name.
type ScreenAsk struct {
	Lead, Key, Text, Project string
	Since                    time.Time // when its screen was first seen as it is now
}

// SyncScreens puts the screen asks in the queue. A screen read before makes nothing new. A newer ask from the tab of an
// open screen row rewrites that row (the lead's newest words, one row). Else the ask is held when the same turn posted it as
// a NEED-OWNER or GOAL ask (heldBy), or it opens a row. Nothing closes a screen row but the owner, Crius or that rewrite: a reply that
// asks nothing ("holding until the owner answers ⏳") does not mean the question was answered (review round 1 of
// 2bca850, P1). Crius's own team asks Crius, not the owner. held names each ask held back; it is also kept for list.
func SyncScreens(home string, now time.Time, asks []ScreenAsk) (held []string, err error) {
	err = locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		changed := false
		for _, a := range asks {
			if from(a.Lead) == "Crius" || slices.ContainsFunc(q.Rows, func(r Row) bool { return r.Line == a.Key }) {
				continue
			}
			title := title(firstAsk(a.Text))
			if a.Project != "" {
				title = a.Project + ": " + title
			}
			surface := a.Key[:strings.LastIndex(a.Key, ":")+1]
			if i := slices.IndexFunc(q.Rows, func(r Row) bool {
				return r.State == Open && r.Screen == a.Lead && strings.HasPrefix(r.Line, surface)
			}); i >= 0 {
				// the owner's "You asked …" was about the old words (review round 2 of 2bca850, P3-3)
				q.Rows[i].Title, q.Rows[i].Do, q.Rows[i].Line = title, a.Text, a.Key
				q.Rows[i].Asked, q.Rows[i].AskedAt, q.Rows[i].Carried = "", "", false
				q.Rows[i].Carded = "" // new words: a new card
				changed = true
				continue
			}
			if by := heldBy(q, a); by != "" {
				held = append(held, a.Lead+" asks on screen ("+firstAsk(a.Text)+"), held: "+by)
				continue
			}
			r := Row{Do: a.Text, Title: title}
			r.ID, r.State, r.Opened, r.From, r.Screen, r.Line = next(q), Open, localStamp(now), from(a.Lead), a.Lead, a.Key
			q.Rows = append(q.Rows, r)
			changed = true
		}
		if err := writeJSON(heldPath(home), held); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return save(home, q)
	})
	return held, err
}

// ScreenHeld gives the screen asks the last SyncScreens held back (wakewatch's last run), for list to show. SyncScreens
// writes the file on every run, so one older than screenSlack says when it was written: wakewatch has not looked since,
// and what it held may be old (review round 2 of 2bca850, P3-5).
func ScreenHeld(home string, now time.Time) ([]string, error) {
	path := heldPath(home)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var held []string
	if err := json.Unmarshal(b, &held); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if at := fi.ModTime(); now.Sub(at) > screenSlack {
		for i := range held {
			held[i] += " (as of " + localStamp(at) + ": wakewatch has not read the tabs since)"
		}
	}
	return held, nil
}

func heldPath(home string) string {
	return filepath.Join(home, "state", "owner-queue.screen-held.json")
}

// screenSlack is how long before its screen was first seen a lead's turn may have posted the NEED-OWNER line that
// asks the same: wakewatch reads each tab every 5 min.
const screenSlack = 15 * time.Minute

// heldBy names the row that has the ask already, "" when none does: an open (or since answered) NEED-OWNER bus line of the ask's project,
// or an open GOAL row of the same lead, that came no earlier than screenSlack before the screen was first seen (the
// same turn wrote both). Nothing else holds: guessing whether two texts ask the same held unrelated questions, and an
// older or answered row of the project said nothing of a new ask (reviews of 2bca850 round 1 P1 and round 2 P1, P2-1).
func heldBy(q *Queue, a ScreenAsk) string {
	project, since := from(a.Lead), localStamp(a.Since)
	slack := localStamp(a.Since.Add(-screenSlack))
	for _, r := range q.Rows {
		switch {
		case r.Screen != "" || r.Opened < slack:
		case r.State != Open && (r.State != Answered || r.AnsweredAt < since):
			// answered after the screen began: the lead has not read the answer yet (review round 3 of 2bca850, P2-1)
		case r.Goal == "" && r.Log != "" && r.From == project:
			return "its NEED-OWNER " + r.ID + " came at " + r.Opened + ", as the screen began (" + since + ")"
		case r.Goal == a.Lead:
			return "its GOAL ask " + r.ID + " came at " + r.Opened + ", as the screen began (" + since + ")"
		}
	}
	return ""
}

var listMarkRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+`)

// firstAsk is the line of a screen ask that asks: the text after its label ("Needs you: …", not "Needs owner:
// nothing"), the label itself when nothing follows it, else its last line that ends on "?", else its last line with a
// word, status emoji taken off (review round 1 of 2bca850: a reply ending on "❓" alone was titled "❓").
func firstAsk(text string) string {
	lines := said(text)
	for _, l := range lines {
		if m := AskLabelRe.FindStringSubmatch(l); m != nil && !nothing(m[1]) {
			if rest := strings.TrimSpace(m[1]); rest != "" {
				return rest
			}
			return strings.Trim(strings.TrimLeft(strings.TrimSpace(l), "-*+#>0123456789.) \t"), "*: ")
		}
	}
	last := ""
	for i := len(lines) - 1; i >= 0; i-- {
		// a list mark and bold are no part of the ask (12-05: "2. What discount %?" was titled "2")
		l := strings.Trim(listMarkRe.ReplaceAllString(strings.Trim(lines[i], "❓✅⏳ \t"), ""), "* \t")
		if strings.HasSuffix(l, "?") {
			return l
		}
		if last == "" && strings.IndexFunc(l, unicode.IsLetter) >= 0 {
			last = l
		}
	}
	return last
}

// said gives the lines of a reply the lead says itself: lines quoted ("> …") or inside a code block are left out (a
// lead quoting a brief's "Needs you: …" asks nothing).
func said(text string) []string {
	var out []string
	fence := false
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") {
			fence = !fence
			continue
		}
		if !fence && !strings.HasPrefix(t, ">") {
			out = append(out, l)
		}
	}
	return out
}

// Asks says a lead's last reply asks the owner something (Crius 10-30 17:15): its last status emoji is ❓; or a line
// opens with an ask label ("Needs you: …") that is not "nothing"; or, with no status emoji, its last line is a question.
// An emoji on a checklist or table line ("- [x] tests ✅") is no status (review round 1 of 2bca850). Turn ends of 10-30:
// leads that write no status emoji ask with a label or end on a question.
func Asks(reply string) bool {
	lines := said(reply)
	emoji := Status(reply)
	if emoji == "❓" {
		return true
	}
	for _, l := range lines {
		if m := AskLabelRe.FindStringSubmatch(l); m != nil && !nothing(m[1]) {
			return true
		}
	}
	if len(lines) == 0 {
		return false
	}
	words := strings.Fields(strings.ReplaceAll(lines[len(lines)-1], "**", ""))
	return emoji == "" && len(words) > 0 && strings.HasSuffix(words[len(words)-1], "?")
}

// Status gives a reply's last status emoji (❓, ✅ or ⏳), "" when it has none. One in a code fence, a quote, a table
// row or on a checklist line is no status.
func Status(reply string) string {
	emoji := ""
	for _, l := range said(reply) {
		if t := strings.TrimSpace(l); !strings.HasPrefix(t, "|") && !checkRe.MatchString(t) {
			for _, r := range t {
				if r == '❓' || r == '✅' || r == '⏳' {
					emoji = string(r)
				}
			}
		}
	}
	return emoji
}

// checkRe opens a checklist line: "- [x] …", "* [ ] …", "[~] …".
var checkRe = regexp.MustCompile(`^(?:[-*+]\s+)?\[[ xX~]\]`)

// nothingRe is a label's text that asks nothing: "Needs you: nothing", "Waiting on you: none", "—", "n/a", "not
// now", the GOAL template's "<what, or "nothing">" (review round 1 of 2bca850); the word may run on ("nothing right
// now.", "nothing. Decided today: …", real turn ends; round 3, P2-2) unless the rest asks (askingRe).
var (
	nothingRe = regexp.MustCompile(`(?i)^\W*(?:(?:nothing|none|no|n/?a|not (?:now|yet))\b|<what\b|$)`)
	// askingRe in the rest of a "nothing" asks after all: "nothing new, but A1 is still open" (round 2, P3-2)
	askingRe = regexp.MustCompile(`(?i)\b(?:but|except|unless)\b|\?`)
)

// nothing says a label's text asks nothing; a label with no text on its line asks with the lines under it.
func nothing(text string) bool {
	return strings.TrimSpace(text) != "" && nothingRe.MatchString(text) && !askingRe.MatchString(text)
}

// AskLabelRe opens a line that asks the owner, as leads write it: "**Needs you:** …", "What I need from you: …",
// "Still open from you: A1, A2 and go", "Three things still need you before the build starts:" (turn ends of 10-30).
// Group 1 is what follows the label.
var AskLabelRe = regexp.MustCompile(`(?i)^[-*>#\d.)\s]*(?:\*\*)?(?:what i need from you|(?:\w+ (?:things?|questions?) )?(?:still )?needs? you|(?:still )?(?:open|waiting) (?:for|from|on) you|needs owner|questions? for you)\b[^:\n]{0,60}:(?:\*\*)?[ \t]*(.*)$`)

// askedOn gives the owner's question on the lead's newest GOAL row, when that row was withdrawn with it: the lead's
// next row carries it once, also when that row opens later, after a hold (reviews of de39210, rounds 1 and 2). A
// question settled on a later row is not carried again (round 3, P2).
func askedOn(q *Queue, lead string) (asked, at string) {
	var last *Row
	for i := range q.Rows {
		if r := &q.Rows[i]; r.Goal == lead {
			last = r
		}
	}
	if last == nil || last.State != Withdrawn || last.Asked == "" || last.Carried {
		return "", ""
	}
	return last.Asked, last.AskedAt
}

// shown names a bus row of project that holds a GOAL ask back: one still open, or one the owner answered at or after
// the block's stamp (a row Crius closed itself holds nothing). "" when there is none.
// byOwner says the owner answered r: from the pane or the CLI (by owner), or relayed by Crius as "[queue qN] owner: …".
func byOwner(r Row) bool {
	return r.AnsweredBy == "owner" || strings.HasPrefix(strings.ToLower(r.Answer), "owner")
}

func shown(q *Queue, project, stamp string) string {
	for _, r := range q.Rows {
		switch {
		case r.Goal != "" || r.Screen != "" || r.From != project:
		case r.State == Open:
			return "its ask " + r.ID + " is open in the queue"
		case r.State == Answered && r.AnsweredAt >= stamp && byOwner(r):
			return "the owner answered " + r.ID + " at " + r.AnsweredAt + ", after its GOAL block (" + stamp + ")"
		}
	}
	return ""
}

// Queue is every row, in the order they were added.
type Queue struct{ Rows []Row }

// syncState is where the queue starts and how far each bus log was read (bytes, and the file's inode: a log replaced
// by another file is read again from the start; rows already there are not added twice).
type syncState struct {
	Since string               `json:"since"`
	Logs  map[string]logCursor `json:"logs"`
}

type logCursor struct {
	Offset int64  `json:"offset"`
	Ino    uint64 `json:"ino"`
}

// ErrNotSetUp is the error of a queue that crius-queue init never made.
var ErrNotSetUp = errors.New("the owner queue was never set up")

func paths(home string) (rows, cursor, lock string) {
	d := filepath.Join(home, "state")
	return filepath.Join(d, "owner-queue.jsonl"), filepath.Join(d, "owner-queue.sync.json"), filepath.Join(d, "owner-queue.lock")
}

// Init sets the queue's start: NEED-OWNER lines dated before since are history ("" takes every line, undated ones too).
// The bus logs are read again from their start at the next sync. Rows already in the queue stay.
func Init(home, since string) error {
	if since != "" {
		if _, err := time.ParseInLocation(stamp, since, time.Local); err != nil {
			return fmt.Errorf("since %q is not YYYY-MM-DDTHH:MM", since)
		}
	}
	return locked(home, func() error {
		_, cur, _ := paths(home)
		return writeJSON(cur, syncState{Since: since, Logs: map[string]logCursor{}})
	})
}

// List syncs the bus logs into the queue and returns it.
func List(home string, now time.Time) (*Queue, error) {
	var q *Queue
	err := locked(home, func() (err error) {
		q, err = syncLocked(home, now)
		return err
	})
	return q, err
}

// Add adds a row Crius writes itself and returns its id. Title and From are needed.
func Add(home string, now time.Time, r Row) (string, error) {
	if strings.TrimSpace(r.Title) == "" || strings.TrimSpace(r.From) == "" {
		return "", errors.New("a row needs a title and a from")
	}
	var id string
	err := locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		r.ID, r.State, r.Opened, r.Log, r.Line = next(q), Open, localStamp(now), "", ""
		q.Rows = append(q.Rows, r)
		id = r.ID
		return save(home, q)
	})
	return id, err
}

// Answer records text as row id's answer. A row already answered is refused: two presses never answer twice. An owner
// answer that asks back (asksBack) keeps the row open, marked with the question.
func Answer(home string, now time.Time, id, text, by string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("an answer needs text")
	}
	return locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(q.Rows, func(r Row) bool { return r.ID == id })
		if i < 0 {
			return fmt.Errorf("no row %s", id)
		}
		if r := q.Rows[i]; r.State != Open {
			return fmt.Errorf("%s is already %s (%q at %s)", id, r.State, r.Answer, r.AnsweredAt)
		}
		if r := &q.Rows[i]; by == "owner" && asksBack(text) && !slices.Contains(r.Options, strings.TrimSpace(text)) {
			r.Asked, r.AskedAt, r.Carried = strings.TrimSpace(text), localStamp(now), false
		} else {
			answer(&q.Rows[i], text, localStamp(now), by)
		}
		return save(home, q)
	})
}

// asksBackRe is an answer that asks a question back instead of deciding (Crius 10-30 16:58: "what you need?" closed
// q13): it ends in "?" (closing quotes, brackets or "!" may follow) or opens with what, why or how.
var asksBackRe = regexp.MustCompile(`(?i)\?[\s"'”’)\]!.]*$|^\s*(?:what|why|how)\b`)

// forwardRe is a Crius line that forwards the owner's question ("[queue q13] owner asks: what you need"): it marks the
// row and leaves it open. Any other Crius line answers, whatever its punctuation (reviews of de39210, rounds 1 and 2).
var forwardRe = regexp.MustCompile(`(?i)^owner\s+ask(?:s|ed)\b[\s:—-]*`)

// asksBack says an owner's answer asks back: the row stays open, marked with the question. A button the owner pressed
// is the row's own option and never asks back.
func asksBack(text string) bool { return asksBackRe.MatchString(text) }

// OpenRows are the rows still open, oldest first (undated ones first: they are the oldest).
func (q *Queue) OpenRows() []Row {
	var out []Row
	for _, r := range q.Rows {
		if r.State == Open {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b Row) int { return strings.Compare(a.Opened, b.Opened) })
	return out
}

// AnsweredOn are the rows answered on now's day, newest first.
func (q *Queue) AnsweredOn(now time.Time) []Row {
	day := now.Format("2006-01-02")
	var out []Row
	for _, r := range q.Rows {
		if r.State == Answered && strings.HasPrefix(r.AnsweredAt, day) {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b Row) int { return strings.Compare(b.AnsweredAt, a.AnsweredAt) })
	return out
}

func answer(r *Row, text, at, by string) {
	r.State, r.Answer, r.AnsweredAt, r.AnsweredBy = Answered, strings.TrimSpace(text), at, by
}

func next(q *Queue) string {
	n := 0
	for _, r := range q.Rows {
		if v, err := strconv.Atoi(strings.TrimPrefix(r.ID, "q")); err == nil && v > n {
			n = v
		}
	}
	return "q" + strconv.Itoa(n+1)
}

// syncLocked reads the rows and every bus log's new whole lines: first every new NEED-OWNER row, then every answer,
// so an answer on one log finds a row from another log of the same read.
func syncLocked(home string, now time.Time) (*Queue, error) {
	rowsPath, curPath, _ := paths(home)
	var cur syncState
	b, err := os.ReadFile(curPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w (%s is missing): run crius-queue init", ErrNotSetUp, curPath)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &cur); err != nil {
		return nil, fmt.Errorf("%s: %w", curPath, err)
	}
	if cur.Logs == nil {
		cur.Logs = map[string]logCursor{}
	}
	if _, err := os.Stat(rowsPath); errors.Is(err, os.ErrNotExist) {
		for _, c := range cur.Logs {
			if c.Offset > 0 { // the bus was read, so rows were saved: new ids would start again at q1
				return nil, fmt.Errorf("%s is missing but the bus was read already: the rows are lost; restore the file"+
					" (crius-queue init starts ids again at q1, and old [queue qN] lines would close new rows)", rowsPath)
			}
		}
	}
	q, err := load(rowsPath)
	if err != nil {
		return nil, err
	}
	logs, err := filepath.Glob(filepath.Join(home, "bus", "*.log"))
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, r := range q.Rows {
		if r.Log != "" {
			have[key(r.Log, r.Line)] = true
		}
	}
	type answerLine struct{ id, text, at, by string }
	var answers []answerLine
	var clears []answerLine // an asker clearing its own row
	added := len(q.Rows)    // rows from here on are new in this read
	changed := false
	for _, l := range logs {
		name := filepath.Base(l)
		lines, c, err := readNew(l, cur.Logs[name])
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", l, err)
		}
		if c != cur.Logs[name] {
			cur.Logs[name], changed = c, true
		}
		for _, line := range lines {
			m := headRe.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
			if m == nil {
				continue
			}
			date, hm, utc, typ, sender, text := m[1], m[2], m[3], m[4], m[5], m[7]
			at := ""
			if date != "" {
				at = date + "T" + hm
			}
			if at != "" && utc == "Z" { // a UTC stamp: the queue keeps local time, like the bus
				if t, err := time.ParseInLocation(stamp, at, time.UTC); err == nil {
					at = localStamp(t)
				}
			}
			tag := tagRe.FindStringSubmatch(text)
			switch {
			case typ == "NEED-OWNER" && tag == nil:
				if have[key(name, line)] || cur.Since != "" && (at == "" || at < cur.Since) {
					continue
				}
				have[key(name, line)] = true
				r := parse(text)
				r.ID, r.State, r.Opened, r.From, r.Log, r.Line = next(q), Open, at, from(sender), name, line
				q.Rows = append(q.Rows, r)
				changed = true
			case tag != nil && strings.HasPrefix(text, tag[0]) && crius[sender] && answerType[typ]: // the tag opens the line
				rest := strings.TrimLeft(text[len(tag[0]):], " :·—-")
				if rest == "" {
					rest = typ
				}
				answers = append(answers, answerLine{tag[1], rest, at, sender})
			case tag != nil && strings.HasPrefix(text, tag[0]) && !crius[sender] && (typ == "DONE" || typ == "INFO"):
				// the asker clears its own blocker ("[queue q156] no longer holds: …"); a tagged update ("[queue q115]
				// round 2 at …") or a reply to the owner's question clears nothing
				if rest := strings.TrimLeft(text[len(tag[0]):], " :·—-"); clearRe.MatchString(rest) {
					clears = append(clears, answerLine{tag[1], rest, at, sender})
				}
			}
		}
	}
	for _, a := range answers {
		for i := range q.Rows {
			// a row its lead withdrew keeps the answer too: the owner decided it (review round 2 of the queue gap)
			switch r := &q.Rows[i]; {
			case r.ID != a.id || r.State != Open && r.State != Withdrawn:
			case forwardRe.MatchString(a.text):
				if q := forwardRe.ReplaceAllString(a.text, ""); a.at >= r.AskedAt && q != r.Asked { // never an older forward read again
					r.Asked, r.AskedAt, r.Carried = q, a.at, false
					changed = true
				}
			default:
				answer(r, a.text, a.at, a.by)
				changed = true
			}
		}
	}
	for _, c := range clears {
		for i := range q.Rows {
			if r := &q.Rows[i]; r.ID == c.id && r.State == Open && r.From == from(c.by) {
				if c.text == "" {
					c.text = "cleared by its asker"
				}
				r.State, r.Answer, r.AnsweredAt, r.AnsweredBy = Withdrawn, c.text, c.at, c.by
				changed = true
			}
		}
	}
	// a bus row of this read that asks what the owner answered before is a repeat, not a new row
	for i := added; i < len(q.Rows); i++ {
		if r := &q.Rows[i]; r.State == Open && markRepeat(q, r) {
			changed = true
		}
	}
	if changed {
		if err := save(home, q); err != nil {
			return nil, err
		}
		if err := writeJSON(curPath, cur); err != nil {
			return nil, err
		}
	}
	return q, tell(home, now, q)
}

// markRepeat makes r a Repeat of the newest row of its asker with the same question (norm: dates and times kept) that
// the owner answered (byOwner: a row Crius closed itself, such as "settled: duplicate", decided nothing) at or before r
// opened, less than repeatWindow before. Else the newest such answer to the question with its dates and times left out
// (loose: "down since 08:10" and "down since 01:05") only goes on r as Earlier, and r opens. False when r is no repeat.
func markRepeat(q *Queue, r *Row) bool {
	exact, like := norm(question(*r)), loose(question(*r))
	if like == "" || r.Opened == "" {
		return false
	}
	var same, near *Row
	for i := range q.Rows {
		c := &q.Rows[i]
		if c.ID == r.ID || c.State != Answered || !byOwner(*c) || c.From != r.From || c.AnsweredAt == "" || c.AnsweredAt > r.Opened ||
			loose(question(*c)) != like {
			continue
		}
		if near == nil || c.AnsweredAt >= near.AnsweredAt {
			near = c
		}
		if norm(question(*c)) == exact && (same == nil || c.AnsweredAt >= same.AnsweredAt) {
			same = c
		}
	}
	if same != nil {
		at, err1 := time.ParseInLocation(stamp, same.AnsweredAt, time.Local)
		asked, err2 := time.ParseInLocation(stamp, r.Opened, time.Local)
		if err1 == nil && err2 == nil && asked.Sub(at) < repeatWindow {
			r.State, r.RepeatOf, r.Answer, r.AnsweredAt, r.AnsweredBy = Repeat, same.ID, same.Answer, same.AnsweredAt, same.AnsweredBy
			return true
		}
	}
	if near != nil {
		// a day later, or other dates or times, may be a new event ("env004 down since 12-12"): the owner sees it again
		r.Earlier = earlier(*near)
	}
	return false
}

// earlier is the note an open row carries of the owner's answer to the same question before.
func earlier(o Row) string { return "you answered on " + o.AnsweredAt + ": " + o.Answer }

// repeatWindow is how long an owner's answer refuses the same question again (lead decision, review 2 of B6).
const repeatWindow = 24 * time.Hour

// question is what a row asks: its Do, else its title.
func question(r Row) string {
	if r.Do != "" {
		return r.Do
	}
	return r.Title
}

var (
	normDateRe = regexp.MustCompile(`\d{4}-\d\d-\d\d(?:[T ]\d\d:\d\d(?::\d\d)?Z?)?|\b\d\d-\d\d\b|\b\d{1,2}:\d\d\b`)
	// clearRe is the text of an asker's tagged line that clears its row: a whole clearing phrase, then the end, ":",
	// "." or a "," that ends the line (the asker's own words on the live bus: "[queue q156] no longer holds: …").
	// "unblocked partly, still need X" and "unblocked - still need X" clear nothing.
	clearRe = regexp.MustCompile(`(?i)^(?:no longer (?:holds|needed|blocks|blocked|asks?)|not needed|unblocked|resolved|withdrawn|withdraws|withdraw|cancelled|cancels|cancel)(?:\s*$|\s*:|\s*\.|\s*,\s*$)`)
)

// norm is a question as two asks are compared for a repeat: lower case, a "[queue qN]" tag out, punctuation as space,
// spaces collapsed. Dates, times, commit shas, ticket and PR numbers and labels such as "Q1" stay: they name what is
// asked ("down since 08:10" is not "down since 01:05"; an approval of one sha is no approval of another).
func norm(s string) string { return words(tagRe.ReplaceAllString(strings.ToLower(s), " ")) }

// loose is norm with dates and times out too: it finds an earlier answer to show as context, never a repeat.
func loose(s string) string {
	return words(normDateRe.ReplaceAllString(tagRe.ReplaceAllString(strings.ToLower(s), " "), " "))
}

// words is s with every rune but letters and digits as a space, spaces collapsed.
func words(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, s)), " ")
}

// tell posts the earlier answer of every Repeat row not told yet to its asker, on the log it asked on (a GOAL repeat:
// the lead's project log), as a Crius ANSWER line whose "[queue qN]" tag is not at the start, so it answers no row.
// Each row is saved as "telling <time>" before its line is written and as told after, so no failure ever posts it
// twice: a row left "telling" (the save after the post failed) is listed as untold, never posted again. A post that
// fails is final too: Told says "not told: …" and list shows it, so the 5-s list read never fails on a post (a log that
// is a copy of another machine's bus gets the line on crius.log instead). Only a failed save is an error.
func tell(home string, now time.Time, q *Queue) error {
	for i := range q.Rows {
		r := &q.Rows[i]
		if r.State != Repeat || r.Told != "" {
			continue
		}
		to, log := r.Goal, ""
		if r.Log != "" {
			if m := headRe.FindStringSubmatch(strings.TrimSuffix(r.Line, "\r")); m != nil {
				to = m[5]
			}
			log = strings.TrimSuffix(r.Log, ".log")
		} else {
			log, _, _ = strings.Cut(to, ":")
		}
		head := "Repeat of [queue " + r.RepeatOf + "], answered " + r.AnsweredAt + ": "
		tail := " (not opened again; recorded as " + r.ID + ")"
		ans := strings.Map(func(c rune) rune {
			if unicode.IsControl(c) {
				return ' '
			}
			return c
		}, r.Answer)
		if room := store.MaxLen - utf8.RuneCountInString(head+tail); utf8.RuneCountInString(ans) > room {
			ans = string([]rune(ans)[:room-1]) + "…"
		}
		line, err := store.FormatLine("ANSWER", "crius", "lead", head+ans+tail, to, now)
		told := localStamp(now)
		if err == nil {
			r.Told = "telling " + told
			if err := save(home, q); err != nil {
				return err
			}
			err = appendLine(home, log, line)
		}
		if errors.Is(err, store.ErrRemoteCopy) && log != "crius" {
			// the asker's log is a copy of another machine's bus: Crius's own bus has it, for Crius to relay
			if err = appendLine(home, "crius", line); err == nil {
				told += " on crius.log (" + log + ".log is a remote copy)"
			}
		}
		if r.Told = told; err != nil {
			r.Told = "not told: " + err.Error()
		}
		if err := save(home, q); err != nil {
			return err
		}
	}
	return nil
}

// Repeats counts the questions refused because the owner answered them already (crius-score: no question asked twice).
func (q *Queue) Repeats() int {
	n := 0
	for _, r := range q.Rows {
		if r.State == Repeat {
			n++
		}
	}
	return n
}

// Card marks row id as shown to the owner as a card by a Crius T3 session, so it is never carded twice. A row carded
// already is left as it is and prev says when it was; a row not open is refused.
func Card(home string, now time.Time, id string) (prev string, err error) {
	err = locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(q.Rows, func(r Row) bool { return r.ID == id })
		if i < 0 {
			return fmt.Errorf("no row %s", id)
		}
		r := &q.Rows[i]
		if r.Carded != "" {
			prev = r.Carded
			return nil
		}
		if r.State != Open {
			return fmt.Errorf("%s is %s, not open: no card", id, r.State)
		}
		r.Carded = localStamp(now)
		return save(home, q)
	})
	return prev, err
}

// readNew reads the whole lines l gained after c; a line still being written waits for its newline.
func readNew(l string, c logCursor) ([]string, logCursor, error) {
	f, err := os.Open(l)
	if err != nil {
		return nil, c, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, c, err
	}
	var ino uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	if ino != c.Ino || fi.Size() < c.Offset { // another file, or cut: read it again; rows already there stay single
		c = logCursor{Ino: ino}
	}
	if fi.Size() == c.Offset {
		return nil, c, nil
	}
	if _, err := f.Seek(c.Offset, io.SeekStart); err != nil {
		return nil, c, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, c, err
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return nil, c, nil
	}
	c.Offset += int64(end + 1)
	return strings.Split(string(b[:end]), "\n"), c, nil
}

// parse splits a NEED-OWNER text into its parts.
func parse(text string) Row {
	text = strings.TrimSpace(text)
	var r Row
	locs := partRe.FindAllStringSubmatchIndex(text, -1)
	do := text
	if len(locs) > 0 {
		do = text[:locs[0][0]]
	}
	for i, l := range locs {
		end := len(text)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		v := strings.TrimSpace(text[l[1]:end])
		switch strings.ToLower(text[l[2]:l[3]]) {
		case "why":
			r.Why = v
		case "unblocks", "blocks":
			r.Unblocks = v
		case "options":
			for _, o := range strings.Split(strings.TrimRight(v, "."), "|") {
				if o = strings.TrimSpace(o); o != "" {
					r.Options = append(r.Options, o)
				}
			}
		}
	}
	// "Options: (A, my pick) keep exit 0 …" in prose is no button list: a button holds a few words.
	if slices.ContainsFunc(r.Options, func(o string) bool { return utf8.RuneCountInString(o) > 40 }) {
		return Row{Do: text, Title: title(text)}
	}
	r.Do = strings.TrimSpace(do)
	r.Title = title(r.Do)
	if r.Title == "" {
		r.Title = title(text)
	}
	return r
}

// title is the first clause of s, at most 72 runes: it ends at the first ". ", "; ", "? " or " — " outside brackets,
// or at ": " after at least 16 runes, so a label ("What: …", "4th: …") is not the whole title. A leading "What:" goes.
func title(s string) string {
	t := strings.TrimSpace(s)
	if l, rest, ok := strings.Cut(t, ": "); ok && strings.EqualFold(l, "what") {
		t = rest
	}
	depth := 0
	for i, r := range t {
		switch r {
		case '(', '[':
			depth++
			continue
		case ')', ']':
			depth = max(0, depth-1)
			continue
		}
		if depth > 0 {
			continue
		}
		rest := t[i:]
		if strings.HasPrefix(rest, ". ") || strings.HasPrefix(rest, "; ") || strings.HasPrefix(rest, " — ") ||
			strings.HasPrefix(rest, ": ") && utf8.RuneCountInString(t[:i]) >= 16 {
			t = t[:i]
			break
		}
		if strings.HasPrefix(rest, "? ") {
			t = t[:i+1]
			break
		}
	}
	t = strings.TrimRight(strings.TrimSpace(t), ".;:")
	if r := []rune(t); len(r) > 72 {
		t = strings.TrimSpace(string(r[:71])) + "…"
	}
	return t
}

// from is who asks: the project of a lead ("upload-central:lead" -> upload-central), Crius for Crius's own lines.
func from(sender string) string {
	p, _, _ := strings.Cut(sender, ":")
	if p == "crius" {
		return "Crius"
	}
	return p
}

func key(log, line string) string {
	h := sha256.Sum256([]byte(log + "\n" + line))
	return hex.EncodeToString(h[:12])
}

func load(path string) (*Queue, error) {
	q := &Queue{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return q, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for n := 1; s.Scan(); n++ {
		if len(bytes.TrimSpace(s.Bytes())) == 0 {
			continue
		}
		var r Row
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		q.Rows = append(q.Rows, r)
	}
	return q, s.Err()
}

func save(home string, q *Queue) error {
	rows, _, _ := paths(home)
	var b bytes.Buffer
	for _, r := range q.Rows {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return replace(rows, b.Bytes())
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return replace(path, append(b, '\n'))
}

// replace writes path whole through a temp file and a rename, so a reader never sees half a file.
func replace(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
	}
	return werr
}

// locked runs fn holding the queue's OS lock; the kernel drops it if the process dies.
func locked(home string, fn func() error) error {
	_, _, lock := paths(home)
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking %s: %w", lock, err)
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}

// localStamp is t as the queue writes and compares its times: local time, to the minute. Every time goes through it,
// so a time given in UTC (T3's updatedAt) compares right with the stamps of bus lines (12-06 01:01: a thread's ask at
// 00:28 local read as 20:28 and was held by a NEED-OWNER answered hours before).
func localStamp(t time.Time) string { return t.In(time.Local).Format(stamp) }

// appendLine posts a line on a bus log; a test swaps it to make the write fail.
var appendLine = store.AppendLine

// Reopen turns repeat row id into a normal open question, for a repeat the asker could not be told ("not told",
// "telling") or one the owner wants to decide again: the earlier answer stays as Earlier. Any other row is refused.
func Reopen(home string, now time.Time, id string) error {
	return locked(home, func() error {
		q, err := syncLocked(home, now)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(q.Rows, func(r Row) bool { return r.ID == id })
		if i < 0 {
			return fmt.Errorf("no row %s", id)
		}
		r := &q.Rows[i]
		if r.State != Repeat {
			return fmt.Errorf("%s is %s, not a repeat", id, r.State)
		}
		r.Earlier = earlier(*r)
		r.State, r.RepeatOf, r.Answer, r.AnsweredAt, r.AnsweredBy, r.Told = Open, "", "", "", "", ""
		return save(home, q)
	})
}
