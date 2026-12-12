// Command goldengen writes the canonical JSON of the admission v3 golden table (T-266 K1, N4):
//
//	go run ./pkg/hashing/supervision/admission/cmd/goldengen -out admission_golden_v3.json
//
// It prints "<sha256>  <file>" so a gate can compare the hash it computes with sha256sum.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"

	"knirvmodels/pkg/hashing/supervision/admission"
)

func main() {
	out := flag.String("out", "admission_golden_v3.json", "file to write")
	flag.Parse()
	b, err := admission.CanonicalGoldenV3()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sum := sha256.Sum256(b)
	fmt.Printf("%s  %s\n", hex.EncodeToString(sum[:]), *out)
}
