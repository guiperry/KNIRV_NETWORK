// Command supplyreport is the READ-ONLY pre-check and issued-versus-burned report
// for the fresh-genesis runbook (T-932). It reads the Oracle state log and prints
// JSON. It never writes, truncates or repairs the log.
//
// Usage: supplyreport --data-dir DIR --expect-cap WHOLE_NRN_BASE_UNITS
//
// Exit status: 0 when the report was printed and nothing is wrong; 3 when only the
// genesis cap differs from --expect-cap (a stale-cap ledger, expected before a
// reset); 2 when non-genesis balances or a torn tail exist (blocks reset); 1 on
// read or parse errors.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

type holder struct {
	Address string `json:"address"`
	Balance string `json:"balance"`
}

type precheck struct {
	Network         string              `json:"network"`
	LogPath         string              `json:"log_path"`
	Records         int                 `json:"records"`
	TornTail        bool                `json:"torn_tail"`
	Owner           string              `json:"owner"`
	CapOK           bool                `json:"cap_ok"`
	LedgerCap       string              `json:"ledger_cap"`
	ExpectedCap     string              `json:"expected_cap"`
	NonGenesisCount int                 `json:"non_genesis_holders"`
	NonGenesis      []holder            `json:"non_genesis_balances"`
	Report          ledger.SupplyReport `json:"supply"`
	Problems        []string            `json:"problems"`
}

func main() {
	dataDir := flag.String("data-dir", "", "Oracle data directory (holds state_log.json)")
	network := flag.String("network", "", "testnet or production (label only)")
	expectCap := flag.String("expect-cap", "", "configured max supply in base units")
	flag.Parse()
	if *dataDir == "" || *expectCap == "" {
		fmt.Fprintln(os.Stderr, "usage: supplyreport --data-dir DIR --expect-cap N [--network testnet|production]")
		os.Exit(1)
	}
	logPath := filepath.Join(*dataDir, "state_log.json")
	records, torn, err := ledger.InspectLog(logPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read ledger:", err)
		os.Exit(1)
	}
	state, err := ledger.Replay(records)
	if err != nil {
		fmt.Fprintln(os.Stderr, "replay ledger:", err)
		os.Exit(1)
	}
	rep, err := ledger.BuildSupplyReport(records)
	if err != nil {
		fmt.Fprintln(os.Stderr, "supply report:", err)
		os.Exit(1)
	}

	out := precheck{
		Network: *network, LogPath: logPath, Records: len(records), TornTail: torn,
		Owner: state.Owner, LedgerCap: state.MaxSupply, ExpectedCap: *expectCap, Report: rep,
	}
	capErr := ledger.CheckSupplyCap(state, *expectCap)
	out.CapOK = capErr == nil
	if capErr != nil {
		out.Problems = append(out.Problems, capErr.Error())
	}

	addrs := make([]string, 0, len(state.Balances))
	for a := range state.Balances {
		addrs = append(addrs, a)
	}
	sort.Strings(addrs)
	for _, a := range addrs {
		if a == state.Owner {
			continue
		}
		b, ok := new(big.Int).SetString(state.Balances[a], 10)
		if ok && b.Sign() != 0 {
			out.NonGenesis = append(out.NonGenesis, holder{Address: a, Balance: b.String()})
		}
	}
	out.NonGenesisCount = len(out.NonGenesis)
	blocking := false
	if out.NonGenesisCount > 0 {
		blocking = true
		out.Problems = append(out.Problems, fmt.Sprintf("%d non-genesis balance(s) exist", out.NonGenesisCount))
	}
	if torn {
		blocking = true
		out.Problems = append(out.Problems, "torn tail in state log")
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "encode:", err)
		os.Exit(1)
	}
	switch {
	case blocking:
		os.Exit(2)
	case !out.CapOK:
		os.Exit(3)
	}
}
