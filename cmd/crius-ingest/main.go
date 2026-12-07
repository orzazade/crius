// crius-ingest: one incremental pass over every source into ~/.crius/state/record.db. See internal/ingest.
package main

import (
	"os"
	"runtime"

	"github.com/orzazade/crius/internal/ingest"
	"github.com/orzazade/crius/internal/quota"
)

func main() {
	if runtime.GOOS == "darwin" { // Claude Code keeps its sign-ins in the macOS keychain
		ingest.ReadMaxUsage = quota.ReadMaxDir
	}
	os.Exit(ingest.Main(os.Args[1:], os.Stdout, os.Stderr))
}
