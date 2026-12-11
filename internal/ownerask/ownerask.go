// Package ownerask checks that a question to the owner stands alone (docs/RULES.md §4).
package ownerask

// Problem is one missing or weak part of a question, said in plain words.
type Problem string

// Check gives what text lacks to stand alone as a question to the owner; nil when it passes.
func Check(text string) []Problem { return nil }

// CheckWithFile passes text that passes Check, or that names a .md question file (found as given, under ~, or in one
// of dirs) that passes.
func CheckWithFile(text string, dirs []string) []Problem { return nil }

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

// CheckAsk gives what AskUserQuestion questions lack; nil when they pass.
func CheckAsk(qs []Question) []Problem { return nil }

// Say joins problems one per line, for a refusal.
func Say(ps []Problem) string { return "" }
