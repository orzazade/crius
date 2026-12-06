package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orzazade/crius/internal/testutil"
)

func TestRunPrintsTheTotalsAndRefusesStrayArguments(t *testing.T) {
	_, home := testutil.Temp(t)
	testutil.Write(t, filepath.Join(home, "bus", "acme.log"), `2026-11-30T10:00 DONE acme:builder -> acme:lead — sha 3f9a1c2d
2026-11-30T12:00 VERIFIED acme:qa -> acme:lead — 3f9a1c2d · ok
`)
	var out, errb strings.Builder
	if rc := run(home, []string{"--json"}, &out, &errb); rc != 0 {
		t.Fatal(rc, errb.String())
	}
	var got struct {
		Totals struct {
			Checks       int `json:"checks"`
			Dones        int `json:"dones"`
			CheckedDones int `json:"checked_dones"`
		} `json:"totals"`
		Tokens string `json:"tokens_note"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err, out.String())
	}
	if got.Totals.Checks != 1 || got.Totals.Dones != 1 || got.Totals.CheckedDones != 1 || !strings.HasPrefix(got.Tokens, "n/a: ") {
		t.Fatalf("%+v", got)
	}
	if rc := run(home, []string{"extra"}, &out, &errb); rc != 2 {
		t.Fatalf("a stray argument is a usage error, got rc %d", rc)
	}
}
