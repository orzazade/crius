package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/orzazade/crius/internal/ownerask"
	"github.com/orzazade/crius/internal/store"
)

// checkOwnerAsk refuses a NEED-OWNER the owner cannot read alone (docs/RULES.md §4): he joins only when asked and did
// not follow the work, and a written rule did not change the asks (owner 12-12: "telling quote wont fix it"). The text
// passes as it is, or names a .md question file that passes: a bus line holds 300 characters. The path is absolute,
// ~/…, or relative to the Crius home or its state folder (Quotes 12-12 02:25 named tickets/…/QUESTION-….md, under
// ~/.crius/state): crius-queue builds the owner's card from the same folders, where a path relative to the
// poster's own folder means nothing.
func checkOwnerAsk(text string) error {
	ps := ownerask.CheckWithFile(text, []string{store.Home(), filepath.Join(store.Home(), "state")})
	if ps == nil {
		return nil
	}
	return fmt.Errorf("a NEED-OWNER must stand alone for an owner who did not follow the work (docs/RULES.md §4); "+
		"add:\n%s", strings.TrimRight(ownerask.Say(ps), "\n"))
}
