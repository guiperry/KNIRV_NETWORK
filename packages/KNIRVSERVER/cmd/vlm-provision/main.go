// vlm-provision explicitly builds a local llama-server artifact. Normal server startup
// never invokes this command.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"knirv-server/internal/vlmserver"
)

func main() {
	dataDir := flag.String("data-dir", "", "VLM data directory")
	flag.Parse()
	if *dataDir == "" {
		fmt.Fprintln(os.Stderr, "vlm-provision: -data-dir is required")
		os.Exit(2)
	}
	host := vlmserver.ProbeHost(*dataDir)
	spec := vlmserver.ChooseBuild(host, vlmserver.FindNVCC())
	_, err := vlmserver.ReprovisionLlama(context.Background(), *dataDir, vlmserver.ReprovisionOptions{Spec: spec, Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }})
	if err != nil {
		fmt.Fprintf(os.Stderr, "vlm-provision: %v\n", err)
		os.Exit(1)
	}
}
