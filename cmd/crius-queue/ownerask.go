package main

import (
	"os"
	"strings"

	"github.com/orzazade/crius/internal/ownerask"
	"github.com/orzazade/crius/internal/ownerqueue"
)

// The default options' descriptions say what each does in a full sentence: crius-hook denies an option said in under
// 8 words (ownerask.CheckAsk).
const (
	doneSays   = "It is done already, so the row closes and the asker is told."
	notNowSays = "The row stays open and the asker keeps waiting for your answer."
)

// fileCard builds r's card from the question it stands on: the .md question file its line names that passes ownerask
// (looked for in dirs), or its own text when that passes. The question is the about and the happened parts with the
// file's path; each option is one choice, its label the mark and the choice's first words, the pick marked
// "(Recommended)" and first. false when r has no such question.
func fileCard(r ownerqueue.Row, dirs []string) (Card, bool) {
	text := strings.TrimSpace(r.Line + "\n" + r.Do)
	path, _ := ownerask.QuestionFile(text, dirs)
	body := ""
	switch {
	case path != "":
		b, err := os.ReadFile(path)
		if err != nil {
			return Card{}, false
		}
		body = string(b)
	case ownerask.Check(r.Do) == nil:
		body = r.Do
	default:
		return Card{}, false
	}
	p := ownerask.Parse(body)
	q := r.From + " asks. What it is about: " + p.About + " What happened: " + p.Happened
	if path != "" {
		q += " (whole question: " + path + ")"
	}
	if r.Earlier != "" { // as card: the same question answered more than a day ago is context
		q += ". You" + strings.TrimPrefix(r.Earlier, "you")
	}
	var opts []Option
	for _, c := range p.Choices {
		o := Option{Label: c.Mark + ". " + firstWords(c.Text, 5), Description: c.Text}
		if c.Mark == p.Pick {
			o.Label += " (Recommended)"
			opts = append([]Option{o}, opts...)
		} else {
			opts = append(opts, o)
		}
	}
	if len(opts) == 1 {
		opts = append(opts, Option{"Not now", notNowSays})
	}
	h := []rune(r.From)
	if len(h) > 12 {
		h = h[:12]
	}
	return Card{ID: r.ID, Question: q, Header: string(h), Options: opts, Unblocks: r.Unblocks,
		Answer: "crius-queue answer " + r.ID + " <label or text>"}, true
}

// firstWords gives the first clause of s (to its first ". ", ";" or ":"), at most n words, "…" when cut.
func firstWords(s string, n int) string {
	if i := strings.IndexAny(s, ";:"); i > 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i > 0 {
		s = s[:i]
	}
	f := strings.Fields(strings.TrimRight(s, "."))
	if len(f) > n {
		return strings.Join(f[:n], " ") + " …"
	}
	return strings.Join(f, " ")
}
