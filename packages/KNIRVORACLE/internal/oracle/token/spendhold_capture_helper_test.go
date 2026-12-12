package token

import (
	"math/big"
	"time"
)

// Capture is a TEST-ONLY wrapper (Q509). The production API has no receipt-less
// exported capture; the existing tests were written against one, so this keeps
// them compiling unchanged by calling the unexported shared body with no receipt.
// It exists only in the test binary: TestOnlyCaptureWithReceiptIsExportedInProduction
// scans the non-test files and fails if an exported Capture ever returns there.
func (n *NRN) Capture(holdID, callID string, cost *big.Int, now time.Time) error {
	return n.capture(holdID, callID, "", cost, now)
}
