//go:build windows

package knirvgateway

import "errors"

// makeFIFO is unavailable on windows; the calling test skips.
func makeFIFO(path string) error {
	return errors.New("named pipes via mkfifo are unsupported on windows")
}
