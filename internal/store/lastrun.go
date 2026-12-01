package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// LastRun is the newest ingest run: when it finished, its status, and why it is not complete.
type LastRun struct {
	Finished string
	Status   string
	Because  []string
}

// ReadLastRun gives the newest source_run row, or nil when there is none. A run that is not complete always has a reason:
// its own (the ingest's PartialBecause), else one that says none was recorded, so a reader never guesses from the other
// counts (12-01: Crius blamed the unknown types for a partial run whose reason was a git warning on another line).
func ReadLastRun(db *sql.DB) (*LastRun, error) {
	var finished, status, stats sql.NullString
	r := &LastRun{}
	err := db.QueryRow("select finished, status, stats from source_run order by id desc limit 1").Scan(&finished, &status,
		&stats)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Finished, r.Status = finished.String, status.String
	if r.Status == "complete" {
		return r, nil
	}
	var st struct{ PartialBecause []string }
	if err := json.Unmarshal([]byte(stats.String), &st); err != nil {
		r.Because = []string{fmt.Sprintf("its stats cannot be read: %v", err)}
	} else if r.Because = st.PartialBecause; len(r.Because) == 0 {
		r.Because = []string{"no reason recorded"}
	}
	return r, nil
}

// Why is the run in one line: "<status> (<finished>)", and for a run that is not complete " because: <reasons>".
func (r *LastRun) Why() string {
	s := fmt.Sprintf("%s (%s)", r.Status, r.Finished)
	if len(r.Because) > 0 {
		s += " because: " + JoinReasons(r.Because)
	}
	return s
}

// JoinReasons gives at most the first 5 reasons, joined by " · ", then "and N more": one damaged log can give hundreds.
func JoinReasons(because []string) string {
	if len(because) <= 5 {
		return strings.Join(because, " · ")
	}
	return strings.Join(because[:5], " · ") + fmt.Sprintf(" · and %d more", len(because)-5)
}
