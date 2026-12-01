package store

import (
	"fmt"
	"testing"
)

func TestJoinReasonsShowsFiveThenHowManyMore(t *testing.T) {
	var r []string
	for i := 1; i <= 7; i++ {
		r = append(r, fmt.Sprint("r", i))
	}
	if got := JoinReasons(r[:2]); got != "r1 · r2" {
		t.Fatal(got)
	}
	if got := JoinReasons(r); got != "r1 · r2 · r3 · r4 · r5 · and 2 more" {
		t.Fatal(got)
	}
}
