// Package guard refuses destructive shell commands in T3 sessions until the owner allows that exact command once
// (owner, 2026-12-07: "Refuse + ask you"). A repo whose .claude/settings.json has its own permissions block loses every
// permissions.ask rule in T3 threads (ARCHITECTURE.md §8, W1), so the "ask me first" list is also enforced by a hook.
//
// The rules are the Bash entries of permissions.ask in the settings files, minus the production ones (Crius refuses
// those always, with its own hook). A refused command leaves an Ask (command, machine, session, T3 thread, folder) that
// the hook posts to the owner inbox; the owner's "Allow once" writes an allow bound to the hash of that session and
// exact command, which expires after a short time and is used up by the first call that matches it.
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

// AsksLost reports whether a session started in project dir loses Claude Code's ask rules in a T3 thread: its
// .claude/settings.json or .claude/settings.local.json has a permissions block (any content; seen 2026-12-07 with an
// ask list, ARCHITECTURE.md §8). Elsewhere the ask rules hold and T3's own approval is the owner's one tap. A file that
// exists but cannot be read or parsed counts as lost: guarding once too often costs a tap, missing a hole costs data.
// A session started in a subfolder is checked up to its git root too (not measured; over-guarding only costs a tap).
func AsksLost(dir string) (bool, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return true, nil // no project folder known (a relative one would follow the cwd): guard
	}
	for _, d := range projectDirs(filepath.Clean(dir)) {
		if lost, err := projectAsksLost(d); lost || err != nil {
			return true, err
		}
	}
	return false, nil
}

// projectDirs are dir and, when dir is inside a git work tree, every folder above it up to that tree's root. The home
// folder is never added above the start folder: its .claude/settings.json is user settings. A session started in the
// home folder itself does read it as its project settings, so there it counts.
func projectDirs(dir string) []string {
	home, _ := os.UserHomeDir()
	dirs := []string{dir}
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return dirs
		}
		up := filepath.Dir(d)
		if up == d || up == home {
			return dirs[:1] // no git root below home: only the start folder is the project
		}
		dirs = append(dirs, up)
	}
}

func projectAsksLost(dir string) (bool, error) {
	for _, name := range []string{"settings.json", "settings.local.json"} {
		p := filepath.Join(dir, ".claude", name)
		raw, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return true, err
		}
		var s map[string]json.RawMessage
		if err := json.Unmarshal(raw, &s); err != nil {
			return true, fmt.Errorf("%s: %w", p, err)
		}
		if _, ok := s["permissions"]; ok { // any block, even null or empty: not measured, so guard
			return true, nil
		}
	}
	return false, nil
}

// glob turns a permission pattern into an anchored regexp: * is any text, and the old "cmd:*" form means cmd and
// anything after it.
func glob(p string) *regexp.Regexp {
	if strings.HasSuffix(p, ":*") {
		p = strings.TrimSuffix(p, ":*") + "*"
	}
	return regexp.MustCompile(`(?s)^` + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, `.*`) + `$`)
}

var shells = []string{"bash", "sh", "zsh", "dash"}

// Match reports the first rule that one of the command's simple commands matches. Each simple command is read with
// the bash parser (lists, pipes, subshells, command substitutions), and the scripts it hands to a shell are read too
// (bash -c / -lc '...', a here-doc fed to bash, eval). Leading assignments, wrappers (sudo, env, timeout, xargs, ...)
// and git's own options before its subcommand are dropped; the rest is matched as its words joined by one space. A
// command the parser cannot read is matched on its raw text.
func Match(rules []Rule, command string) (Rule, bool, error) {
	res := make([]*regexp.Regexp, len(rules))
	for i, r := range rules {
		res[i] = glob(r.Pattern)
	}
	var hit Rule
	found := false
	try := func(words []string) {
		line := strings.Join(words, " ")
		for i, re := range res {
			if !found && re.MatchString(line) {
				hit, found = rules[i], true
			}
		}
	}
	var visit func(cmd string, depth int)
	visit = func(cmd string, depth int) {
		if depth > 3 || found {
			return
		}
		f, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
		if err != nil {
			try([]string{strings.TrimSpace(cmd)})
			return
		}
		syntax.Walk(f, func(n syntax.Node) bool {
			if found {
				return false
			}
			switch n := n.(type) {
			case *syntax.Stmt:
				// a here-doc fed to a shell is a script: bash <<'EOF' ... EOF
				if c, ok := n.Cmd.(*syntax.CallExpr); ok && len(c.Args) > 0 && slices.Contains(shells, filepath.Base(wordText(c.Args[0]))) {
					for _, r := range n.Redirs {
						if r.Hdoc != nil {
							visit(wordText(r.Hdoc), depth+1)
						}
					}
				}
			case *syntax.CallExpr:
				words := make([]string, 0, len(n.Args))
				for _, w := range n.Args {
					words = append(words, wordText(w))
				}
				words = normalize(words)
				if len(words) == 0 {
					return true
				}
				switch name := filepath.Base(words[0]); {
				case slices.Contains(shells, name):
					if s, ok := shellScript(words); ok {
						visit(s, depth+1)
					}
				case name == "eval":
					visit(strings.Join(words[1:], " "), depth+1)
				}
				try(words)
			}
			return true
		})
	}
	visit(command, 0)
	return hit, found, nil
}

// shellScript is the script of `sh [options] -c script` (any option word holding c, such as -lc or -ec).
func shellScript(words []string) (string, bool) {
	hasC := false
	i := 1
	for ; i < len(words) && strings.HasPrefix(words[i], "-") && !strings.HasPrefix(words[i], "--"); i++ {
		if strings.Contains(words[i], "c") {
			hasC = true
		}
	}
	if hasC && i < len(words) {
		return words[i], true
	}
	return "", false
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

// wrappers run the command after their own options; the value lists the options that take the next word as a value.
var wrappers = map[string][]string{
	"sudo": {"-u", "-g", "-h", "-p", "-C", "-D", "-r", "-t", "-U", "-T"}, "env": {"-u", "-C", "-S"}, "command": nil,
	"nohup": nil, "time": nil, "exec": {"-a"}, "nice": {"-n"}, "timeout": {"-s", "-k", "--signal", "--kill-after"},
	"xargs":  {"-I", "-L", "-n", "-P", "-s", "-d", "-E", "-a", "--arg-file", "--delimiter", "--max-args", "--max-procs"},
	"stdbuf": {"-i", "-o", "-e"}, "ionice": {"-c", "-n", "-p"},
}

var gitValueOptions = []string{"-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env"}

func normalize(w []string) []string {
	for len(w) > 0 {
		vals, ok := wrappers[filepath.Base(w[0])]
		if !ok {
			break
		}
		name := filepath.Base(w[0])
		w = w[1:]
		for len(w) > 0 && (strings.HasPrefix(w[0], "-") || name == "env" && strings.Contains(w[0], "=")) {
			if slices.Contains(vals, w[0]) && len(w) > 1 {
				w = w[1:]
			}
			w = w[1:]
		}
		if name == "timeout" && len(w) > 0 {
			w = w[1:] // the duration
		}
		if name == "xargs" && len(w) > 0 {
			w = append(slices.Clip(w), "{xargs}") // the words xargs adds at run time
		}
	}
	if len(w) > 0 && filepath.Base(w[0]) == "git" {
		out := []string{"git"}
		i := 1
		for i < len(w) && strings.HasPrefix(w[i], "-") {
			if slices.Contains(gitValueOptions, w[i]) && i+1 < len(w) {
				i += 2
				continue
			}
			i++ // --no-pager, --git-dir=..., --work-tree=...
		}
		return append(out, w[i:]...)
	}
	return w
}

// Ask is one refused command waiting for the owner. ID is new for every card, so the inbox never takes a second
// card for the same command as a repeat of an earlier answer; the allow is found by the session and command instead.
type Ask struct {
	ID       string    `json:"id"`
	Session  string    `json:"session"`
	Thread   string    `json:"thread,omitempty"` // the T3 thread that asked, told when the owner answers
	Command  string    `json:"command"`
	Host     string    `json:"host"`
	Cwd      string    `json:"cwd"`
	Rule     string    `json:"rule"`
	Created  time.Time `json:"created"`
	Answered string    `json:"answered,omitempty"` // the owner's answer; a closed ask lets the next refusal ask again
}

type allow struct {
	ID      string    `json:"id"`
	Key     string    `json:"key"`
	Expires time.Time `json:"expires"`
}

// Store keeps asks and allows in Dir ($CRIUS_HOME/state/guard). RowClosed, when set, reports whether the inbox row of
// card id is no longer open (answered or settled outside crius-queue answer): such an ask is closed too.
type Store struct {
	Dir       string
	RowClosed func(id string) bool
}

const (
	AskAgainAfter = 24 * time.Hour   // an unanswered ask older than this is posted again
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

// slot names the files of one session and command.
func slot(session, command string) string { return "k" + key(session, command)[:16] }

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
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func (s Store) askPath(session, command string) string {
	return filepath.Join(s.Dir, "asks", slot(session, command)+".json")
}

// Ask records a refused command and reports whether it is new (then the caller posts it to the owner, and Drops it
// when the post fails). While an ask for the same session and command is open (not answered, younger than
// AskAgainAfter), the same ask is returned and nothing is posted again.
func (s Store) Ask(a Ask, now time.Time) (Ask, bool, error) {
	p := s.askPath(a.Session, a.Command)
	if raw, err := os.ReadFile(p); err == nil {
		var old Ask
		if json.Unmarshal(raw, &old) == nil && old.Answered == "" && now.Sub(old.Created) < AskAgainAfter &&
			(s.RowClosed == nil || !s.RowClosed(old.ID)) {
			return old, false, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return a, false, err
	}
	a.Created = now
	h := sha256.Sum256([]byte(key(a.Session, a.Command) + now.Format(time.RFC3339Nano)))
	a.ID = "g" + hex.EncodeToString(h[:])[:16]
	return a, true, writeJSON(p, a)
}

// Drop removes an ask whose card could not be posted, so the next refusal tries again.
func (s Store) Drop(a Ask) error { return os.Remove(s.askPath(a.Session, a.Command)) }

// find is the ask with card id.
func (s Store) find(id string) (Ask, string, error) {
	files, err := filepath.Glob(filepath.Join(s.Dir, "asks", "k*.json"))
	if err != nil {
		return Ask{}, "", err
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return Ask{}, "", err
		}
		var a Ask
		if json.Unmarshal(raw, &a) == nil && a.ID == id {
			return a, f, nil
		}
	}
	return Ask{}, "", fmt.Errorf("no guard ask %s on this machine", id)
}

// Answer closes ask id with the owner's answer; for AllowAnswer it also writes a one-time allow valid for ttl. It must
// run on the machine the ask came from (host): the hook reads allows only from its own machine.
func (s Store) Answer(id, answer, host string, ttl time.Duration, now time.Time) (Ask, error) {
	a, p, err := s.find(id)
	if err != nil {
		return a, err
	}
	if a.Host != host {
		return a, fmt.Errorf("guard ask %s came from %s, not %s: write the allow there", id, a.Host, host)
	}
	if strings.EqualFold(strings.TrimSpace(answer), AllowAnswer) {
		al := allow{ID: id, Key: key(a.Session, a.Command), Expires: now.Add(ttl)}
		if err := writeJSON(filepath.Join(s.Dir, "allow", slot(a.Session, a.Command)+".json"), al); err != nil {
			return a, err
		}
	}
	a.Answered = strings.TrimSpace(answer)
	return a, writeJSON(p, a)
}

// Consume uses up the allow for this session and exact command, if one exists and has not expired. The allow file is
// renamed away first, so two calls at once cannot both use it; an expired one is removed too.
func (s Store) Consume(session, command string, now time.Time) (bool, error) {
	p := filepath.Join(s.Dir, "allow", slot(session, command)+".json")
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
