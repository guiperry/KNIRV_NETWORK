package mining

import "errors"

// ErrNRNBalanceUnverified is returned when the invoker's NRN balance cannot be
// checked. No ledger balance check is implemented, so the balance is never
// assumed sufficient.
var ErrNRNBalanceUnverified = errors.New("NRN balance cannot be verified: no ledger balance check is implemented")

// ErrMCPInvocationNotImplemented is returned when a capability is invoked but no
// MCP client is wired. No call is made and no result is fabricated.
var ErrMCPInvocationNotImplemented = errors.New("MCP invocation is not implemented: no MCP client is wired")

// failClosedBalanceCheck refuses every balance check until a real ledger check exists.
func failClosedBalanceCheck() error {
	return ErrNRNBalanceUnverified
}

// failClosedInvoke refuses every invocation until a real MCP client exists.
// It never returns a result.
func failClosedInvoke() (interface{}, error) {
	return nil, ErrMCPInvocationNotImplemented
}
