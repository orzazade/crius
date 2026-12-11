// Package ownerask checks that a question to the owner stands alone (docs/RULES.md §4). The owner joins only when asked
// and did not follow the work: "whenever it needs to ask me a question it should be well explained like it explains
// someone 12 yrs old and not was there, clear explanation, source and what is expected decision" (owner, 2026-12-12).
// A written rule did not change the asks, so bus-post (NEED-OWNER) and crius-hook (a ❓ turn end, AskUserQuestion)
// refuse one that fails here.
//
// A question passes with four labelled parts (plain, bold or a heading, any case):
//
//	What it is about: at least 8 plain words; ids (row 47, PR 9196, a sha, AB#…, Q9, J5) are not counted
//	What happened:    background, at least 8 plain words, and where it came from (who asked, a comment, a ticket, a path)
//	Options:          1 to 3 items marked A./B./C. or 1./2./3., each at least 8 plain words
//	My pick:          names one of the options, and why
package ownerask

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// Problem is one missing or weak part of a question, said in plain words.
type Problem string

const (
	partAbout    = "What it is about:"
	partHappened = "What happened:"
	partOptions  = "Options:"
	partPick     = "My pick:"
)

// minWords is how many plain words the about part, the happened part and each option need.
const minWords = 8

// labelWords are the labels a part may open with, in a few wordings.
const labelWords = `what (?:it|this) is about|what it['’]?s about|what happened|(?:the )?options?|(?:the )?choices?|(?:my |our |your )?pick|recommendation`

var (
	// headingRe is a markdown heading line; one that opens with a label ("## Options (pick one)") becomes "label: rest".
	headingRe   = regexp.MustCompile(`(?m)^[ \t]*#{1,6}[ \t]*(.+?)[ \t\r]*$`)
	headLabelRe = regexp.MustCompile(`(?i)^(` + labelWords + `)[ \t]*(?::(.*)|(\(.*\))?)$`)
	// labelRe finds the labels; group 1 is the label. The char before it is no letter, so "tooptions:" is none, and a
	// label in a one-line bus text is found mid-line. "What happened and why it needs you:" is a happened label.
	labelRe = regexp.MustCompile(`(?i)(?:^|[^\pL\pN])(what happened[^:\n]{0,40}?|` + labelWords + `)[ \t]*:`)
	// markRe is an option mark at a line start or after a space: "A. ", "B) ", "2: ", "A — ". Group 1 is the mark.
	markRe = regexp.MustCompile(`(?:^|[\s(])([A-D1-4])(?:[.):]|[ \t]+[—–-])[ \t\r\n]`)
	// pickRe is an option a pick may name: "A", "option B", "(2)". Upper case only: "a quick fix" names none, and "I"
	// ("I'd go with A") is no option.
	pickRe = regexp.MustCompile(`(?:^|[^\pL\pN])(?:[Oo]ption\s+)?([A-D]|[1-4])(?:[^\pL\pN]|$)`)
	// sourceRe names where something came from: a path, a file with an extension, a URL, or a word for a person's
	// words or a record (comment, ticket, screenshot, …).
	sourceRe = regexp.MustCompile(`(?i)(?:https?://|[\w~.-]*/[\w.-]+|\b[\w-]+\.(?:md|png|jpe?g|gif|txt|log|pdf|json|ya?ml|html|csv|go|rs|cs|ts|tsx|js|py|sh|sql)\b|\b(?:asked|asks|said|says|wrote|writes|reported|raised|comment(?:s|ed)?|ticket|screenshots?|e-?mail|message|meeting|work item|bus line|AB#\d+|PR \d+)\b)`)
	// mdRe is a .md path a text names (group 1).
	mdRe = regexp.MustCompile("(?:^|[\\s(`\"'])((?:~/|/|\\./)?[\\w.@+-]+(?:/[\\w.@+-]+)*\\.md)\\b")
	// idWords are words that only label the id after them ("row 47", "PR 9196").
	idWords = map[string]bool{"row": true, "rows": true, "pr": true, "prs": true, "ticket": true, "tickets": true,
		"item": true, "items": true, "sha": true, "commit": true, "ab": true, "wi": true, "bug": true, "story": true,
		"task": true, "build": true, "run": true, "q": true, "j": true}
)

// kind gives which part a label opens.
func kind(label string) string {
	l := strings.ToLower(label)
	switch {
	case strings.Contains(l, "about"):
		return partAbout
	case strings.HasPrefix(l, "what happened"):
		return partHappened
	case strings.Contains(l, "option"), strings.Contains(l, "choice"):
		return partOptions
	default:
		return partPick
	}
}

// parts splits text into its labelled parts. Per kind, the first label that opens a line wins, else the first one
// anywhere (a one-line bus text): "we see two options: …" inside the background does not take the options part from
// an "Options:" line below it. Each part runs to the next chosen label.
func parts(text string) map[string]string {
	text = strings.NewReplacer("**", "", "__", "").Replace(text)
	text = headingRe.ReplaceAllStringFunc(text, func(h string) string {
		m := headingRe.FindStringSubmatch(h)
		if lm := headLabelRe.FindStringSubmatch(m[1]); lm != nil {
			return lm[1] + ":" + lm[2] + lm[3]
		}
		return h
	})
	type label struct {
		kind        string
		start, body int
		opensLine   bool
	}
	chosen := map[string]label{}
	for _, l := range labelRe.FindAllStringSubmatchIndex(text, -1) {
		lb := label{kind: kind(text[l[2]:l[3]]), start: l[2], body: l[1]}
		line := text[strings.LastIndexByte(text[:l[2]], '\n')+1 : l[2]]
		lb.opensLine = strings.TrimLeft(line, " \t-*>") == ""
		if c, ok := chosen[lb.kind]; !ok || lb.opensLine && !c.opensLine {
			chosen[lb.kind] = lb
		}
	}
	var ls []label
	for _, l := range chosen {
		ls = append(ls, l)
	}
	sort.Slice(ls, func(i, j int) bool { return ls[i].start < ls[j].start })
	out := map[string]string{}
	for i, l := range ls {
		end := len(text)
		if i+1 < len(ls) {
			end = ls[i+1].start
		}
		out[l.kind] = strings.TrimSpace(text[l.body:end])
	}
	return out
}

// plainWords counts the words of s that are not ids: a word with a digit (47, AB#98208, Q9, a sha), a path, a single
// letter, or a word that only labels the id after it ("row" in "row 47").
func plainWords(s string) int {
	toks := strings.Fields(s)
	clean := func(t string) string {
		return strings.TrimFunc(t, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	isID := func(t string) bool {
		return strings.ContainsFunc(t, unicode.IsDigit) || strings.Contains(t, "/") || strings.Contains(t, "#")
	}
	n := 0
	for i, t := range toks {
		c := clean(t)
		if isID(t) || len([]rune(c)) < 2 || !strings.ContainsFunc(c, unicode.IsLetter) {
			continue
		}
		if idWords[strings.ToLower(c)] && i+1 < len(toks) && isID(toks[i+1]) {
			continue
		}
		n++
	}
	return n
}

// Choice is one option of a question: its mark (A, B, 1, …) and its text.
type Choice struct{ Mark, Text string }

// choices gives the items of an options part: marks in order from A (or 1), each with its text.
func choices(s string) []Choice {
	var cs []Choice
	var starts, ends []int
	next := ""
	for _, l := range markRe.FindAllStringSubmatchIndex(s, -1) {
		m := s[l[2]:l[3]]
		if next == "" && (m == "A" || m == "1") || m == next {
			cs, starts, ends = append(cs, Choice{Mark: m}), append(starts, l[1]), append(ends, l[2])
			next = string(rune(m[0] + 1))
		}
	}
	for i := range cs {
		end := len(s)
		if i+1 < len(cs) {
			end = ends[i+1]
		}
		// a bullet before the next mark ("- B. …") is not this choice's text
		cs[i].Text = strings.TrimRight(strings.Join(strings.Fields(s[starts[i]:end]), " "), " -*+")
	}
	return cs
}

// Parts are a question's parts as Check reads them, spaces joined; Pick is the mark of the chosen option, "" when the
// pick names none of them.
type Parts struct {
	About, Happened, PickText, Pick string
	Choices                         []Choice
}

// Parse reads text's parts as Check does.
func Parse(text string) Parts {
	p := parts(text)
	j := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	r := Parts{About: j(p[partAbout]), Happened: j(p[partHappened]), PickText: j(p[partPick]), Choices: choices(p[partOptions])}
	r.Pick, _ = pickOf(r.PickText, r.Choices)
	return r
}

// pickOf gives the option a pick names: the first mark in it that is one of cs (any mark when cs is empty); else ""
// and the first mark it names, if any.
func pickOf(pick string, cs []Choice) (string, string) {
	first := ""
	for _, m := range pickRe.FindAllStringSubmatch(pick, -1) {
		if len(cs) == 0 || slices.ContainsFunc(cs, func(c Choice) bool { return c.Mark == m[1] }) {
			return m[1], ""
		}
		if first == "" {
			first = m[1]
		}
	}
	return "", first
}

// Check gives what text lacks to stand alone as a question to the owner; nil when it passes.
func Check(text string) []Problem {
	p := parts(text)
	var ps []Problem
	add := func(f string, a ...any) { ps = append(ps, Problem(fmt.Sprintf(f, a...))) }
	if about, ok := p[partAbout]; !ok {
		add("missing %q: say in plain words which feature or screen this is about (%d+ words; ids like row 47, PR 9196, Q9 or a sha do not count)", partAbout, minWords)
	} else if n := plainWords(about); n < minWords {
		add("%q has %d plain words; it needs %d+ that someone who was not there understands (ids like row 47, PR 9196, Q9 or a sha do not count)", partAbout, n, minWords)
	}
	if h, ok := p[partHappened]; !ok {
		add("missing %q: give the background and where it came from (who asked, which comment or ticket, a file or screenshot path)", partHappened)
	} else {
		if n := plainWords(h); n < minWords {
			add("%q has %d plain words; say what happened and why it needs the owner (%d+ words)", partHappened, n, minWords)
		}
		if !HasSource(h) {
			add("%q does not say where this came from: name who asked, which comment or ticket, or a file or screenshot path", partHappened)
		}
	}
	cs := choices(p[partOptions])
	if o, ok := p[partOptions]; !ok {
		add("missing %q: list 1 to 3 choices as A./B./C., each saying what it changes for users and what it costs", partOptions)
	} else if len(cs) == 0 {
		add("%q has no items marked A./B./C. (or 1./2./3.), each on its own line or after a space: %q", partOptions, short(o))
	} else {
		if len(cs) > 3 {
			add("%q has %d choices; give at most 3", partOptions, len(cs))
		}
		for _, c := range cs {
			if n := plainWords(c.Text); n < minWords {
				add("%q choice %s has %d plain words; say in %d+ what it changes for users and what it costs", partOptions, c.Mark, n, minWords)
			}
		}
	}
	if pick, ok := p[partPick]; !ok {
		add("missing %q: name one choice and say why", partPick)
	} else {
		switch m, other := pickOf(pick, cs); {
		case m == "" && other == "":
			add("%q does not name a choice: write its letter (A, B or C) and why", partPick)
		case m == "":
			var ms []string
			for _, c := range cs {
				ms = append(ms, c.Mark)
			}
			add("%q names %s, which is not one of the choices (%s)", partPick, other, strings.Join(ms, ", "))
		}
		if plainWords(pick) < 4 {
			add("%q does not say why: add the reason in a few words", partPick)
		}
	}
	return ps
}

// short is s cut to a few words, to quote in a problem.
func short(s string) string {
	if f := strings.Fields(s); len(f) > 8 {
		return strings.Join(f[:8], " ") + " …"
	}
	return strings.Join(strings.Fields(s), " ")
}

// HasSource says s names where something came from: a path or file, a URL, or who asked or which comment, ticket or
// screenshot.
func HasSource(s string) bool { return sourceRe.MatchString(s) }

// Named gives the .md paths text names, in order, each once.
func Named(text string) []string {
	var named []string
	for _, m := range mdRe.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(named, m[1]) {
			named = append(named, m[1])
		}
	}
	return named
}

// QuestionFile gives the first .md file text names that passes Check, found as given (a ~/ path under the home
// folder) or, for a relative path, in the first of dirs that has it; "" and each named file's problems (prefixed with
// its path) when none passes.
func QuestionFile(text string, dirs []string) (path string, problems []Problem) {
	for _, n := range Named(text) {
		p, ok := find(n, dirs)
		if !ok {
			where := "as given"
			if !filepath.IsAbs(n) && !strings.HasPrefix(n, "~/") {
				where = "in " + strings.Join(dirs, ", ")
			}
			problems = append(problems, Problem(fmt.Sprintf("%s: not found (looked %s)", n, where)))
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			problems = append(problems, Problem(fmt.Sprintf("%s: not read: %v", p, err)))
			continue
		}
		fp := Check(string(b))
		if fp == nil {
			return p, nil
		}
		for _, x := range fp {
			problems = append(problems, Problem(p+": "+string(x)))
		}
	}
	return "", problems
}

// CheckWithFile passes text that passes Check, or that names a .md question file that passes (QuestionFile). When it
// fails, the problems are the text's own, then each named file's, then a hint that a file can carry the question.
func CheckWithFile(text string, dirs []string) []Problem {
	own := Check(text)
	if own == nil {
		return nil
	}
	path, fps := QuestionFile(text, dirs)
	if path != "" {
		return nil
	}
	return append(append(own, fps...),
		Problem("or write the whole question in a .md file with these parts and name its path"))
}

// find gives the file a named path means: ~/… under the home folder, an absolute path as it is, a relative one in the
// first of dirs that has it.
func find(name string, dirs []string) (string, bool) {
	exists := func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().IsRegular() }
	if rest, ok := strings.CutPrefix(name, "~/"); ok {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		p := filepath.Join(h, rest)
		return p, exists(p)
	}
	if filepath.IsAbs(name) {
		return name, exists(name)
	}
	for _, d := range dirs {
		if p := filepath.Join(d, name); d != "" && exists(p) {
			return p, true
		}
	}
	return "", false
}

// Question is one AskUserQuestion question, as its tool_input has it.
type Question struct {
	Question string   `json:"question"`
	Options  []Option `json:"options"`
}

// Option is one answer button of a Question.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Words an AskUserQuestion needs: the question, and each option's description.
const (
	minAskWords    = 30
	minOptionWords = 8
)

// CheckAsk gives what AskUserQuestion questions lack; nil when they pass. The question is the about, the happened
// and the source in one; each option's description says what it changes and costs; the pick is the option marked
// "(Recommended)".
func CheckAsk(qs []Question) []Problem {
	var ps []Problem
	add := func(f string, a ...any) { ps = append(ps, Problem(fmt.Sprintf(f, a...))) }
	for i, q := range qs {
		at := fmt.Sprintf("question %d", i+1)
		if n := len(strings.Fields(q.Question)); n < minAskWords {
			add("%s is %d words; write at least %d words: what this is about in plain words, what happened, where it came from", at, n, minAskWords)
		}
		if !HasSource(q.Question) {
			add("%s names no source: who asked, which comment or ticket, or a file or screenshot path", at)
		}
		rec := false
		for _, o := range q.Options {
			rec = rec || strings.Contains(strings.ToLower(o.Label), "(recommended)")
			if n := len(strings.Fields(o.Description)); n < minOptionWords {
				add("%s option %q says %d words; say in at least %d words what it changes for users and what it costs", at, o.Label, n, minOptionWords)
			}
		}
		if !rec {
			add("%s marks no pick: add \"(Recommended)\" to your pick's label", at)
		}
	}
	return ps
}

// Say joins problems one per line, for a refusal.
func Say(ps []Problem) string {
	var b strings.Builder
	for _, p := range ps {
		b.WriteString("- " + string(p) + "\n")
	}
	return b.String()
}
