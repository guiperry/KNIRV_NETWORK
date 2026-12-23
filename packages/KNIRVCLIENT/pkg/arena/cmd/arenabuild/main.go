// Command arenabuild builds KNIRVARENA and refreshes pkg/arena/dist, which the
// desktop client embeds. Run it through make client-arena.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"knirv-installer/pkg/arena"
)

func main() {
	src := flag.String("src", arena.SourceDir("../KNIRVARENA"), "KNIRVARENA checkout (default $KNIRVARENA_DIR or ../KNIRVARENA)")
	out := flag.String("out", "pkg/arena/dist", "embed directory for the built Arena")
	flag.Parse()

	info, err := arena.Build(context.Background(), *src, *out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "arenabuild:", err)
		os.Exit(1)
	}
	fmt.Printf("KNIRVARENA commit %s (path commit %s, dirty=%t) -> %s\n", info.Commit, info.PathCommit, info.Dirty, *out)
}
