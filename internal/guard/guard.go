// Package guard refuses destructive shell commands in Claude sessions until the owner allows that exact command once
// (owner, 2026-12-07: "Refuse + ask you"). In T3 threads, which all run in full-access mode, the permissions.ask rules
// of settings.json never fire (ARCHITECTURE.md §8, W1), so the "ask me first" list must be enforced by a hook.
//
// The rules are the Bash entries of permissions.ask in the settings files, minus the production ones (Crius refuses
// those always, with its own hook). A refused command leaves an Ask (command, machine, session, folder) that the hook
// posts to the owner inbox; the owner's "Allow once" writes an allow bound to the hash of that session and exact
// command, which expires after a short time and is used up by the first call that matches it.
package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// Rule is one guarded pattern: the text inside Bash(...) of a permissions.ask entry, and the file it came from.
type Rule struct {
	Pattern string
	Source  string
}

// LoadRules reads the Bash ask entries of each settings file that exists, in order, without duplicates, leaving out
// every entry that names prod (any case). A file that exists but cannot be read or parsed is an error: no rules from it
// would let every command through.
func LoadRules(paths []string) ([]Rule, error) {
	var rules []Rule
	seen := map[string]bool{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var s struct {
			Permissions struct {
				Ask []string `json:"ask"`
			} `json:"permissions"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		for _, e := range s.Permissions.Ask {
			pat, ok := strings.CutPrefix(e, "Bash(")
			if !ok || !strings.HasSuffix(pat, ")") {
				continue
			}
			pat = strings.TrimSuffix(pat, ")")
			if strings.Contains(strings.ToLower(pat), "prod") || seen[pat] {
				continue
			}
			seen[pat] = true
			rules = append(rules, Rule{Pattern: pat, Source: p})
		}
	}
	return rules, nil
}

// SettingsFiles are the files the rules come from: the personal and the work settings, and the session's own config
// dir (a worker login dir on a box).
func SettingsFiles(home, configDir string) []string {
	files := []string{filepath.Join(home, ".claude", "settings.json"), filepath.Join(home, ".claude-work", "settings.json")}
	if configDir != "" {
		if p := filepath.Join(configDir, "settings.json"); !slices.Contains(files, p) {
			files = append(files, p)
		}
	}
	return files
}

// glob turns a permission pattern into an anchored regexp: * is any text, and the old "cmd:*" form means cmd and
// anything after it.
func glob(p string) *regexp.Regexp {
	if strings.HasSuffix(p, ":*") {
		p = strings.TrimSuffix(p, ":*") + "*"
	}
	return regexp.MustCompile(`(?s)^` + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, `.*`) + `$`)
}

// Match reports the first rule that one of the command's simple commands matches. Each simple command is read with
// the bash parser (lists, pipes, subshells, command substitutions, bash -c '...'), with leading assignments and the
// wrappers sudo, env, command, nohup, time and exec dropped, and git's own options before its subcommand (-C dir,
// -c key=value) dropped, then matched as its words joined by one space. A command the parser cannot read is matched
// on its raw text.
func Match(rules []Rule, command string) (Rule, bool, error) {
	res := make([]*regexp.Regexp, len(rules))
	for i, r := range rules {
		res[i] = glob(r.Pattern)
	}
	var hit Rule
	found := false
	var visit func(cmd string, depth int)
	try := func(words []string) {
		line := strings.Join(words, " ")
		for i, re := range res {
			if !found && re.MatchString(line) {
				hit, found = rules[i], true
			}
		}
	}
	visit = func(cmd string, depth int) {
		f, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
		if err != nil {
			try([]string{strings.TrimSpace(cmd)})
			return
		}
		syntax.Walk(f, func(n syntax.Node) bool {
			c, ok := n.(*syntax.CallExpr)
			if !ok || found {
				return !found
			}
			words := make([]string, 0, len(c.Args))
			for _, w := range c.Args {
				words = append(words, wordText(w))
			}
			words = normalize(words)
			if len(words) >= 3 && slices.Contains([]string{"bash", "sh", "zsh"}, filepath.Base(words[0])) && words[1] == "-c" && depth < 3 {
				visit(words[2], depth+1)
			}
			try(words)
			return true
		})
	}
	visit(command, 0)
	return hit, found, nil
}

// wordText is a word's value when it is literal text (plain, single- or double-quoted), else its source text.
func wordText(w *syntax.Word) string {
	var b strings.Builder
	for _, p := range w.Parts {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				if l, ok := q.(*syntax.Lit); ok {
					b.WriteString(l.Value)
				} else {
					b.WriteString(printNode(q))
				}
			}
		default:
			b.WriteString(printNode(p))
		}
	}
	return b.String()
}

func printNode(n syntax.Node) string {
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, n); err != nil {
		return "?"
	}
	return b.String()
}

var wrappers = map[string]bool{"sudo": true, "env": true, "command": true, "nohup": true, "time": true, "exec": true}

func normalize(w []string) []string {
	for len(w) > 0 {
		switch {
		case wrappers[filepath.Base(w[0])]:
			w = w[1:]
			for len(w) > 0 && (strings.HasPrefix(w[0], "-") || strings.Contains(w[0], "=") && !strings.HasPrefix(w[0], "=")) {
				w = w[1:] // the wrapper's own options and env's VAR=value words
			}
			continue
		}
		break
	}
	if len(w) > 0 && filepath.Base(w[0]) == "git" {
		out := []string{"git"}
		i := 1
		for i < len(w) && strings.HasPrefix(w[i], "-") {
			if (w[i] == "-C" || w[i] == "-c") && i+1 < len(w) {
				i += 2
				continue
			}
			i++ // --no-pager, --git-dir=..., --work-tree=...
		}
		return append(out, w[i:]...)
	}
	return w
}

// Ask is one refused command waiting for the owner.
type Ask struct {
	ID      string    `json:"id"`
	Session string    `json:"session"`
	Command string    `json:"command"`
	Host    string    `json:"host"`
	Cwd     string    `json:"cwd"`
	Rule    string    `json:"rule"`
	Created time.Time `json:"created"`
}

type allow struct {
	ID      string    `json:"id"`
	Key     string    `json:"key"`
	Expires time.Time `json:"expires"`
}

// Store keeps asks and allows in Dir ($CRIUS_HOME/state/guard).
type Store struct{ Dir string }

const (
	AskAgainAfter = 24 * time.Hour   // how long one refused command asks only once
	AllowFor      = 15 * time.Minute // how long the owner's yes stays usable
	AllowAnswer   = "Allow once"     // the card option that writes the allow (crius-queue answer)
)

// Host is this machine's short name, lower case: what an ask records and an allow must match.
func Host() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	h, _, _ = strings.Cut(strings.ToLower(h), ".")
	return h
}

func key(session, command string) string {
	h := sha256.Sum256([]byte(session + "\x00" + command))
	return hex.EncodeToString(h[:])
}

// ID is the ask id for a session and an exact command.
func ID(session, command string) string { return "g" + key(session, command)[:16] }

var tagRe = regexp.MustCompile(`\[guard (g[0-9a-f]{16})\]`)

// Tag finds the "[guard gID]" tag a guard ask carries on its bus line.
func Tag(text string) (string, bool) {
	m := tagRe.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Ask records a refused command and reports whether it is new (then the caller posts it to the owner). The same
// session and command ask again only after AskAgainAfter.
func (s Store) Ask(a Ask, now time.Time) (Ask, bool, error) {
	a.ID = ID(a.Session, a.Command)
	p := filepath.Join(s.Dir, "asks", a.ID+".json")
	if raw, err := os.ReadFile(p); err == nil {
		var old Ask
		if json.Unmarshal(raw, &old) == nil && now.Sub(old.Created) < AskAgainAfter {
			return old, false, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return a, false, err
	}
	a.Created = now
	return a, true, writeJSON(p, a)
}

// Allow writes a one-time allow for ask id, valid for ttl. It must run on the machine the ask came from (host): the
// hook reads allows only from its own machine.
func (s Store) Allow(id, host string, ttl time.Duration, now time.Time) (Ask, error) {
	var a Ask
	raw, err := os.ReadFile(filepath.Join(s.Dir, "asks", id+".json"))
	if err != nil {
		return a, fmt.Errorf("no guard ask %s on this machine: %w", id, err)
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, fmt.Errorf("guard ask %s: %w", id, err)
	}
	if a.Host != host {
		return a, fmt.Errorf("guard ask %s came from %s, not %s: write the allow there", id, a.Host, host)
	}
	return a, writeJSON(filepath.Join(s.Dir, "allow", id+".json"), allow{ID: id, Key: key(a.Session, a.Command), Expires: now.Add(ttl)})
}

// Consume uses up the allow for this session and exact command, if one exists and has not expired. The allow file is
// renamed away first, so two calls at once cannot both use it; an expired one is removed too.
func (s Store) Consume(session, command string, now time.Time) (bool, error) {
	id := ID(session, command)
	p := filepath.Join(s.Dir, "allow", id+".json")
	taken := fmt.Sprintf("%s.taken.%d.%d", p, os.Getpid(), now.UnixNano())
	if err := os.Rename(p, taken); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	raw, err := os.ReadFile(taken)
	if rmErr := os.Remove(taken); err == nil {
		err = rmErr
	}
	if err != nil {
		return false, err
	}
	var al allow
	if err := json.Unmarshal(raw, &al); err != nil {
		return false, err
	}
	return al.Key == key(session, command) && now.Before(al.Expires), nil
}
