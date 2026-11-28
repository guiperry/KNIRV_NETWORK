//go:build race

package cloudflare

// raceFactor scales the wall-clock bounds of the redaction timing tests. Race
// instrumentation slows the scan about 35x at load ~30 (64 KB worst shape: 150 ms
// without -race, 5.3 s with it), so 5 was too tight: it failed on run 2 of 3.
// 10 leaves about 2x headroom over that measurement. The code is not changed.
const raceFactor = 10
