// Command migrate-error-node-proto rewrites legacy error_node:<id> rows into the
// protojson shape used by graph.StoreErrorNode. It runs offline, once.
//
// Safety:
//   - Dry run is the default. The rows are classified and reported, nothing is
//     written, and no marker is recorded. Pass -apply to write.
//   - -db is required. The directory must already exist and hold a LevelDB; the
//     command never creates a database.
//   - A run refuses to start if the migration marker is already present, in
//     dry-run and apply mode alike.
//   - Any corrupt, unknown-status or unrepresentable row stops the run before
//     anything is written.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/syndtr/goleveldb/leveldb"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/graph"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the command and returns its exit code: 0 success, 1 failure, 2 usage.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("migrate-error-node-proto", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dbPath := fs.String("db", "", "path to an existing KNIRVCHAIN LevelDB directory (required)")
	apply := fs.Bool("apply", false, "write the migration and record the marker; without it the run is a dry run")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *dbPath == "" {
		fmt.Fprintln(stderr, "migrate-error-node-proto: -db is required")
		return 2
	}

	db, err := openLevelDB(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "migrate-error-node-proto: open database: %v\n", err)
		return 1
	}
	defer db.Close()

	ns := graph.NewNodeStore(db, nil)
	rep, err := graph.MigrateErrorNodeProto(ns, graph.MigrateOptions{
		DryRun:     !*apply,
		IsNotFound: isLevelDBNotFound,
	})
	if rep != nil {
		fmt.Fprintf(stdout, "scanned=%d converted=%d unchanged=%d corrupt=%d unknown_status=%d unrepresentable=%d written=%d dry_run=%t\n",
			rep.Scanned, rep.Converted, rep.Unchanged, rep.Corrupt, rep.UnknownStatus, rep.Unrepresentable, rep.Written, rep.DryRun)
		for _, p := range rep.Problems {
			fmt.Fprintln(stderr, "problem:", p)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "migrate-error-node-proto: %v\n", err)
		return 1
	}
	return 0
}

// openLevelDB opens an existing LevelDB directory through the adapter. It checks
// that the path is an existing directory first, so a typo never creates a new
// database.
func openLevelDB(path string) (database.LevelDBManager, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errors.New("path is not a directory")
	}
	a, err := database.OpenLevelDBAdapter(path)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// isLevelDBNotFound reports true only for the LevelDB "key not found" error, so an
// unreadable marker is never mistaken for an absent one.
func isLevelDBNotFound(err error) bool {
	return errors.Is(err, leveldb.ErrNotFound)
}
