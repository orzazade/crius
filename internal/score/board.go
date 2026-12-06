package score

import (
	"fmt"
	"strings"
)

// Board is crius-score's count as the goal report's scoreboard reads it (B8): every team-week row with its tokens,
// which team-weeks had bus lines, and why a column has no number or a partial one.
type Board struct {
	Rows     []Row             // Rows(Count(home)), with tokens from record.db when it can be read
	Active   map[string]bool   // Result.Active: "week project" with a bus line of the team that ISO week
	Missing  map[string]string // Result.Missing: a source that does not exist; its columns are n/a, never 0
	TokensNA string            // "": tokens were read from record.db; else "n/a: why"
	Partial  []string          // what the counts leave out (lines not read, bad rows, a store read without its -wal)
	// BigContext is B7's spend per "week project" (SpendByWeek): the scoreboard shows the share of list-price spend in
	// requests above CtxAbove context, pooled over the weeks and teams of a line; nil: record.db not read (n/a)
	BigContext map[string]*Spend
}

// ReadBoard counts home read only, as Report does, and adds each team-week's tokens.
func ReadBoard(home string) (*Board, error) {
	r, err := Count(home)
	if err != nil {
		return nil, err
	}
	b := &Board{Rows: Rows(r), Active: r.Active, Missing: r.Missing}
	for _, p := range []struct {
		n    int
		what string
	}{{r.Skipped, "bus lines outside the bus grammar not read"}, {r.BadEscapes, "escapes.tsv rows with a bad date not counted"},
		{r.Vanished, "files gone while read, skipped"}} {
		if p.n > 0 {
			b.Partial = append(b.Partial, fmt.Sprintf("%s: %d", p.what, p.n))
		}
	}
	db, note := openRecord(home)
	if db == nil {
		b.TokensNA = note
		return b, nil
	}
	defer db.Close()
	if note != "" {
		b.Partial = append(b.Partial, "tokens: "+strings.Trim(note, " ()"))
	}
	spend, err := SpendByWeek(home, db)
	if err != nil {
		b.TokensNA = "n/a: " + err.Error()
		return b, nil
	}
	b.Rows, _ = fillTokens(b.Rows, spend)
	b.BigContext = spend
	return b, nil
}
