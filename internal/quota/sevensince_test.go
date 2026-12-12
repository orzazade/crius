package quota

import (
	"database/sql"
	"reflect"
	"testing"
	"time"
)

// 12-12 (owner): the digest shows what background work costs, so each Max login's 7-day share over the last 24 h: the
// newest reading minus the one closest to 24 h ago. A line that measured nothing (a heartbeat) may repeat another
// login's window and is no reading; a window reset between the two readings makes the difference meaningless.
func TestSevenSinceIsTheNewestReadingMinusTheOneClosestToSince(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	reset, next := now.Add(72*time.Hour).Unix(), now.Add(-2*time.Hour).Unix()
	at := func(ago time.Duration, pct float64, reset int64, kind string) sample {
		return sample{ts: now.Add(-ago), kind: kind, seven: sql.NullFloat64{Float64: pct, Valid: true},
			reset: sql.NullInt64{Int64: reset, Valid: true}}
	}
	r := &Report{Now: now, Accounts: []AcctUse{{Login: "a", Name: "max1"}, {Login: "b", Name: "max3"}},
		byLogin: map[string][]sample{
			"a": {at(30*time.Hour, 10, reset, "usage"), at(25*time.Hour, 18, reset, "usage"), at(20*time.Hour, 22, reset, "usage"),
				at(time.Hour, 41, reset, "usage"), at(time.Minute, 90, reset+999999, "heartbeat")},
			"b": {at(23*time.Hour, 70, next-7*24*3600, "t3"), at(time.Hour, 5, next+7*24*3600, "t3")},
		}}
	got := r.SevenSince(since)
	want := []SevenChange{
		{Login: "a", Name: "max1", Now: 41, NowAt: now.Add(-time.Hour), Then: 18, ThenAt: now.Add(-25 * time.Hour)},
		{Login: "b", Name: "max3", Now: 5, NowAt: now.Add(-time.Hour), Then: 70, ThenAt: now.Add(-23 * time.Hour), Reset: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SevenSince:\n got %+v\nwant %+v", got, want)
	}
}

// A reading with no reset time says nothing about a reset: it is never read as a reset at time 0.
func TestSevenSinceReadsNoResetFromAReadingWithoutOne(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	r := &Report{Now: now, Accounts: []AcctUse{{Login: "c", Name: "max1"}},
		byLogin: map[string][]sample{"c": {
			{ts: now.Add(-24 * time.Hour), kind: "usage", seven: sql.NullFloat64{Float64: 20, Valid: true}},
			{ts: now.Add(-time.Hour), kind: "usage", seven: sql.NullFloat64{Float64: 30, Valid: true},
				reset: sql.NullInt64{Int64: now.Add(72 * time.Hour).Unix(), Valid: true}},
		}}}
	got := r.SevenSince(now.Add(-24 * time.Hour))
	if len(got) != 1 || got[0].Reset || got[0].Now != 30 || got[0].Then != 20 {
		t.Fatalf("SevenSince: got %+v, want max1 20 -> 30 with no reset", got)
	}
}
