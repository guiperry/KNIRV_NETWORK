package main

import (
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	logPath := flag.String("log", "", "path to the state_log.json to rebuild the leaf list for (required)")
	dryRun := flag.Bool("dry-run", true, "print the plan without writing anything; pass -dry-run=false to write")
	force := flag.Bool("force", false, "replace an existing leaf list, including an empty one (the existing list is backed up first)")
	truncateTorn := flag.Bool("truncate-torn-tail", false, "cut an undecodable final line (a torn write) out of the state log; the log is backed up byte for byte first; a log with no torn tail is left alone")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: ledger-leaves-rewrite -log <state_log.json> [-dry-run=false] [-force] [-truncate-torn-tail]")
		fmt.Fprintln(flag.CommandLine.Output(), "One-time operator command: builds <log>.leaves from the state log. Stop the node first.")
		fmt.Fprintln(flag.CommandLine.Output(), "Dry run is the default and writes nothing. See RUNBOOK.md next to this command.")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *logPath == "" {
		fmt.Fprintln(os.Stderr, "ledger-leaves-rewrite: -log is required")
		os.Exit(2)
	}
	err := run(options{
		LogPath:          *logPath,
		DryRun:           *dryRun,
		Force:            *force,
		TruncateTornTail: *truncateTorn,
		Now:              time.Now,
		Out:              os.Stdout,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "ledger-leaves-rewrite:", err)
		os.Exit(1)
	}
}
