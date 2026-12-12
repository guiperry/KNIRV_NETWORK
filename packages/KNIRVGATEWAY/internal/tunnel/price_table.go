package tunnel

// Price table for metered gateway routes (Q509 / Q484). DORMANT: the relay open is
// never a charge (cost 0), and no metered route exists yet, so nothing in production
// calls this. It exists so the first metered route has a typed, config-driven price
// source from day one.
//
// Owner rule (Q484): the built-in default is cost 0, and an EMPTY table means cost 0
// for every resource and action: there is no metered route until a price is set.
// Units: every amount is NRN BASE UNITS (18 decimals: 1 NRN = 10^18 base units),
// written as a canonical decimal string and parsed with math/big, never multiplied
// from whole NRN in uint64. The gate counts spend in uint64 base units (the signed
// ticket field is uint64), so a price above 2^64-1 (about 18.4 NRN) is REFUSED at
// load: it could never be charged against a ticket anyway.
//
// A NON-empty table prices only what it names: a resource and action it does not
// name is denied (ErrPriceNotSet), never silently free.
//
// Example (JSON): {"prices":[{"resource":"knirv://x","action":"invoke","base_units":"1000"}]}

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
)

var (
	// ErrPriceNotSet is returned by Lookup on a non-empty table for a resource and
	// action it does not price (deny).
	ErrPriceNotSet = errors.New("no price is set for this resource and action (denied)")
	// ErrPriceTableSyntax is returned for a price table that is not one strict JSON object.
	ErrPriceTableSyntax = errors.New("price table is not valid strict JSON")
	// ErrPriceEntry is returned for an unusable entry (empty names, duplicate, bad amount).
	ErrPriceEntry = errors.New("price table entry is not usable")
	// ErrPriceTooLarge is returned for a price above the uint64 the gate and the signed ticket can carry.
	ErrPriceTooLarge = errors.New("price exceeds 2^64-1 base units (about 18.4 NRN): the signed ticket cannot carry it")
)

const maxPriceTableBytes = 256 << 10

type priceEntryWire struct {
	Resource  string `json:"resource"`
	Action    string `json:"action"`
	BaseUnits string `json:"base_units"`
}

type priceTableWire struct {
	Prices []priceEntryWire `json:"prices"`
}

// PriceTable maps (resource, action) to a price in NRN base units. The zero value
// and nil are the empty table (cost 0 everywhere).
type PriceTable struct {
	prices map[[2]string]uint64
}

// LoadPriceTable parses a strict JSON price table. Empty input is the empty table.
func LoadPriceTable(data []byte) (*PriceTable, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return &PriceTable{}, nil
	}
	if len(data) > maxPriceTableBytes {
		return nil, ErrPriceTableSyntax
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var w priceTableWire
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPriceTableSyntax, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrPriceTableSyntax
	}
	t := &PriceTable{prices: make(map[[2]string]uint64, len(w.Prices))}
	for _, e := range w.Prices {
		if e.Resource == "" || e.Action == "" {
			return nil, ErrPriceEntry
		}
		amount, err := parseBaseUnits(e.BaseUnits)
		if err != nil {
			return nil, err
		}
		k := [2]string{e.Resource, e.Action}
		if _, dup := t.prices[k]; dup {
			return nil, ErrPriceEntry
		}
		t.prices[k] = amount
	}
	return t, nil
}

// parseBaseUnits parses a canonical non-negative decimal (no sign, space, exponent,
// fraction or leading zero; at most 20 digits) into uint64 base units through big.Int.
func parseBaseUnits(s string) (uint64, error) {
	if s == "" || len(s) > 20 || (len(s) > 1 && s[0] == '0') {
		return 0, ErrPriceEntry
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, ErrPriceEntry
		}
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return 0, ErrPriceEntry
	}
	if n.Cmp(new(big.Int).SetUint64(math.MaxUint64)) > 0 {
		return 0, ErrPriceTooLarge
	}
	return n.Uint64(), nil
}

// Lookup returns the price in base units. An empty (or nil) table is cost 0 for
// everything. A non-empty table returns ErrPriceNotSet for a pair it does not name.
func (p *PriceTable) Lookup(resource, action string) (uint64, error) {
	if p == nil || len(p.prices) == 0 {
		return 0, nil
	}
	v, ok := p.prices[[2]string{resource, action}]
	if !ok {
		return 0, ErrPriceNotSet
	}
	return v, nil
}

// PriceFunc is the seam a metered route takes (DESIGN W4): cost is never read from
// a ticket or a request, only from here.
func (p *PriceTable) PriceFunc() func(resource, action string) (uint64, error) {
	return p.Lookup
}
