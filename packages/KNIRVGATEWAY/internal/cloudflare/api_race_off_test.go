//go:build !race

package cloudflare

// raceFactor scales the wall-clock bounds of the redaction timing tests. Without
// -race the bounds apply as written.
const raceFactor = 1
