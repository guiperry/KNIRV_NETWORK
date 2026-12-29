package ledger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"strings"
)

// decodeUseNumber decodes one JSON value from payload into v with
// json.Decoder.UseNumber, so every number that lands in an `any` field becomes a
// json.Number holding the original digits (no float64 rounding above 2^53, no
// "1e+21" form from 1e21 up), and then requires the payload to end there: data
// after the value is an error, exactly as json.Unmarshal reported it. A token
// that is not a valid JSON number (12a, 1.2.3, 0x10, --1, NaN) is a syntax error;
// 1e999999 is a valid JSON number and is kept as text (it is never parsed here).
//
// T-183: KindProposalUpsert, KindVoteCast, KindParamsSet and (U2a)
// KindValidatorUpsert (its any-typed Metadata) decode through it, so a big.Int
// amount (1e21 and up, or above 2^53) inside their any-typed payload is stored
// with its digits instead of the float64 form ("1e+21", rounded digits).
func decodeUseNumber(payload []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON value")
	}
	return nil
}

// Apply is the one deterministic state-transition function. The live path and
// replay both call it, so a bug can never make a restart produce different
// state from the live process.
//
// It has no wall clock, no randomness and no map-iteration dependence: adding a
// record can only touch the keys named in its payload.
//
// Apply applies one LIVE record to s (the oracle's write path). Live writes refuse
// an empty or non-canonical money-moving amount (T-1031 ruling OQ-1409); every
// amount is checked before any state moves, so a refused record leaves s unchanged.
func Apply(s *State, r Record) error {
	return applyRecord(s, r, true)
}

// ApplyReplay applies one HISTORIC record (replay or catch-up of an existing log).
// It takes HEAD's reading of every money-moving amount, so records written before
// T-1031 replay to the same state whatever their amounts. No strict check runs.
func ApplyReplay(s *State, r Record) error {
	return applyRecord(s, r, false)
}

func applyRecord(s *State, r Record, live bool) error {
	ensureOptionalMaps(s)
	switch r.Kind {
	case KindGenesis:
		var g Genesis
		if err := json.Unmarshal(r.Payload, &g); err != nil {
			return fmt.Errorf("genesis: %w", err)
		}
		s.ChainID, s.Name, s.Symbol, s.Owner = g.ChainID, g.Name, g.Symbol, g.Owner
		s.InitialSupply, s.MaxSupply = g.InitialSupply, g.MaxSupply
		s.TotalSupply = g.InitialSupply
		s.Balances[g.Owner] = g.InitialSupply

	case KindTokenMint:
		var m TokenMint
		if err := json.Unmarshal(r.Payload, &m); err != nil {
			return fmt.Errorf("token_mint: %w", err)
		}
		if err := applyMint(s, m); err != nil {
			return fmt.Errorf("token_mint: %w", err)
		}

	case KindTokenBurn:
		var b TokenBurn
		if err := json.Unmarshal(r.Payload, &b); err != nil {
			return fmt.Errorf("token_burn: %w", err)
		}
		if err := applyBurn(s, b); err != nil {
			return fmt.Errorf("token_burn: %w", err)
		}

	case KindTokenTransfer:
		var t TokenTransfer
		if err := json.Unmarshal(r.Payload, &t); err != nil {
			return fmt.Errorf("token_transfer: %w", err)
		}
		if err := strictAmount(t.Amount, live); err != nil {
			return fmt.Errorf("token_transfer: %w", err)
		}
		if err := subFromBalance(s, t.From, t.Amount); err != nil {
			return err
		}
		if err := addToBalance(s, t.To, t.Amount); err != nil {
			return err
		}
		if t.SetNonce {
			s.Nonces[t.From]++
		}

	case KindTokenFee:
		var f TokenFee
		if err := json.Unmarshal(r.Payload, &f); err != nil {
			return fmt.Errorf("token_fee: %w", err)
		}
		if err := strictAmount(f.Burn, live); err != nil {
			return fmt.Errorf("token_fee burn: %w", err)
		}
		if err := strictAmount(f.Reward, live); err != nil {
			return fmt.Errorf("token_fee reward: %w", err)
		}
		total := addDecimal(f.Burn, f.Reward)
		if err := subFromBalance(s, f.From, total); err != nil {
			return err
		}
		if err := addToBalance(s, f.RewardPool, f.Reward); err != nil {
			return err
		}
		s.TotalSupply = subDecimal(s.TotalSupply, f.Burn)

	case KindWalletRegister:
		var w WalletRegister
		if err := json.Unmarshal(r.Payload, &w); err != nil {
			return fmt.Errorf("wallet_register: %w", err)
		}
		s.Registered[w.Address] = true

	case KindValidatorUpsert:
		var v ValidatorUpsert
		if err := decodeUseNumber(r.Payload, &v); err != nil {
			return fmt.Errorf("validator_upsert: %w", err)
		}
		meta, err := json.Marshal(v.Metadata)
		if err != nil {
			return fmt.Errorf("validator_upsert metadata: %w", err)
		}
		s.Validators[v.Address] = ValidatorState{
			Stake: v.Stake, Active: v.Active, Jailed: v.Jailed, Reason: v.Reason, Metadata: meta,
		}

	case KindValidatorRemove:
		var v ValidatorRemove
		if err := json.Unmarshal(r.Payload, &v); err != nil {
			return fmt.Errorf("validator_remove: %w", err)
		}
		delete(s.Validators, v.Address)

	case KindProposalUpsert:
		var p ProposalUpsert
		if err := decodeUseNumber(r.Payload, &p); err != nil {
			return fmt.Errorf("proposal_upsert: %w", err)
		}
		raw, err := json.Marshal(p.Proposal)
		if err != nil {
			return fmt.Errorf("proposal_upsert payload: %w", err)
		}
		s.Proposals[p.ID] = raw

	case KindVoteCast:
		var v VoteCast
		if err := decodeUseNumber(r.Payload, &v); err != nil {
			return fmt.Errorf("vote_cast: %w", err)
		}
		raw, err := json.Marshal(v.Vote)
		if err != nil {
			return fmt.Errorf("vote_cast payload: %w", err)
		}
		if s.Votes[v.ProposalID] == nil {
			s.Votes[v.ProposalID] = map[string]json.RawMessage{}
		}
		s.Votes[v.ProposalID][v.Voter] = raw

	case KindParamsSet:
		var p ParamsSet
		if err := decodeUseNumber(r.Payload, &p); err != nil {
			return fmt.Errorf("params_set: %w", err)
		}
		raw, err := json.Marshal(p.Params)
		if err != nil {
			return fmt.Errorf("params_set payload: %w", err)
		}
		s.Params = raw

	case KindGovernanceState:
		var g GovernanceState
		// UseNumber: the snapshot carries big.Int amounts as JSON numbers. Decoding
		// them into the any fields as float64 would round anything above 2^53 and
		// print 1e21 and up as "1e+21", which big.Int cannot read back (a restart
		// then fails to hydrate governance). json.Number keeps the digits verbatim.
		dec := json.NewDecoder(bytes.NewReader(r.Payload))
		dec.UseNumber()
		if err := dec.Decode(&g); err != nil {
			return fmt.Errorf("governance_state: %w", err)
		}
		// json.Unmarshal rejected trailing data after the value; keep that.
		if _, err := dec.Token(); err != io.EOF {
			return fmt.Errorf("governance_state: unexpected data after the JSON value")
		}
		raw, err := json.Marshal(g)
		if err != nil {
			return fmt.Errorf("governance_state payload: %w", err)
		}
		s.Governance = raw

	case KindBondHold:
		var h BondHold
		if err := json.Unmarshal(r.Payload, &h); err != nil {
			return fmt.Errorf("bond_hold: %w", err)
		}
		// A hold only ever creates or refreshes a pending escrow; if a later
		// release/refund record already advanced the status, keep that status.
		if existing, ok := s.Bonds[h.HoldID]; ok && existing.Status != BondStatusPending {
			break
		}
		s.Bonds[h.HoldID] = BondState{
			HoldID: h.HoldID, Operator: h.Operator, Amount: h.Amount,
			RootRegistryID: h.RootRegistryID, ExpiresAtUnix: h.ExpiresAtUnix,
			EscrowAddr: h.EscrowAddr, Status: h.Status,
		}

	case KindBondRelease:
		var rel BondRelease
		if err := json.Unmarshal(r.Payload, &rel); err != nil {
			return fmt.Errorf("bond_release: %w", err)
		}
		bs, ok := s.Bonds[rel.HoldID]
		if !ok {
			return fmt.Errorf("bond_release: unknown hold %q", rel.HoldID)
		}
		bs.Status = rel.Status
		bs.BootNodeChainID = rel.BootNodeChainID
		bs.BootNodeAddress = rel.BootNodeAddress
		bs.ConsumedChainID = rel.ConsumedChainID
		s.Bonds[rel.HoldID] = bs

	case KindSpendHold:
		var h SpendHold
		if err := json.Unmarshal(r.Payload, &h); err != nil {
			return fmt.Errorf("spend_hold: %w", err)
		}
		// A hold only ever creates or refreshes a pending spend hold; if a later
		// capture/settle record already advanced the status, keep that status.
		if existing, ok := s.SpendHolds[h.HoldID]; ok && existing.Status != SpendStatusPending {
			break
		}
		s.SpendHolds[h.HoldID] = SpendState{
			HoldID: h.HoldID, ConnectionID: h.ConnectionID, Operator: h.Operator,
			Cap: h.Cap, Spent: "0", RootRegistryID: h.RootRegistryID,
			ExpiresAtUnix: h.ExpiresAtUnix, EscrowAddr: h.EscrowAddr, Status: h.Status,
			Captures: map[string]string{}, RefundAddr: h.RefundAddr, Class: h.Class,
		}

	case KindSpendCapture:
		var c SpendCapture
		if err := json.Unmarshal(r.Payload, &c); err != nil {
			return fmt.Errorf("spend_capture: %w", err)
		}
		sh, ok := s.SpendHolds[c.HoldID]
		if !ok {
			return fmt.Errorf("spend_capture: unknown hold %q", c.HoldID)
		}
		if err := strictAmount(c.Burn, live); err != nil {
			return fmt.Errorf("spend_capture burn: %w", err)
		}
		// A capture against a signed delivery receipt (T-235 K1) is checked
		// against its ticket and the resource's record seq before anything moves.
		if c.TicketID != "" {
			if err := applySignedCaptureBinding(s, c); err != nil {
				return err
			}
		}
		// Move the captured split out of the escrow (mirrors the live path).
		if c.Burn != "" && c.Burn != "0" {
			if err := subFromBalance(s, c.EscrowAddr, c.Burn); err != nil {
				return fmt.Errorf("spend_capture burn: %w", err)
			}
			if err := addToBalance(s, c.BurnAddr, c.Burn); err != nil {
				return fmt.Errorf("spend_capture burn: %w", err)
			}
			s.TotalSupply = subDecimal(s.TotalSupply, c.Burn)
		}
		if c.Publisher != "" && c.Publisher != "0" {
			if err := subFromBalance(s, c.EscrowAddr, c.Publisher); err != nil {
				return fmt.Errorf("spend_capture publisher: %w", err)
			}
			if err := addToBalance(s, c.PubAddr, c.Publisher); err != nil {
				return fmt.Errorf("spend_capture publisher: %w", err)
			}
		}
		if c.Host != "" && c.Host != "0" {
			if err := subFromBalance(s, c.EscrowAddr, c.Host); err != nil {
				return fmt.Errorf("spend_capture host: %w", err)
			}
			if err := addToBalance(s, c.HostAddr, c.Host); err != nil {
				return fmt.Errorf("spend_capture host: %w", err)
			}
		}
		if c.ExpertAdvisor != "" && c.ExpertAdvisor != "0" {
			if err := subFromBalance(s, c.EscrowAddr, c.ExpertAdvisor); err != nil {
				return fmt.Errorf("spend_capture expertAdvisor: %w", err)
			}
			if err := addToBalance(s, c.ExpertAdvisorAddr, c.ExpertAdvisor); err != nil {
				return fmt.Errorf("spend_capture expertAdvisor: %w", err)
			}
		}
		sh.Spent = addDecimal(sh.Spent, c.Cost)
		if sh.Captures == nil {
			sh.Captures = map[string]string{}
		}
		sh.Captures[c.CallID] = c.Cost
		if c.ReceiptID != "" {
			if sh.Receipts == nil {
				sh.Receipts = map[string]string{}
			}
			sh.Receipts[c.ReceiptID] = c.CallID
		}
		if sh.Spent == sh.Cap {
			sh.Status = SpendStatusCapturedFull
		} else {
			sh.Status = SpendStatusCapturedPartial
		}
		s.SpendHolds[c.HoldID] = sh

	case KindSpendReserve:
		var rv SpendReserve
		if err := json.Unmarshal(r.Payload, &rv); err != nil {
			return fmt.Errorf("spend_reserve: %w", err)
		}
		sh, ok := s.SpendHolds[rv.HoldID]
		if !ok {
			return fmt.Errorf("spend_reserve: unknown hold %q", rv.HoldID)
		}
		if _, dup := sh.Reserved[rv.CallID]; dup {
			return fmt.Errorf("spend_reserve: call %q already reserved on hold %q", rv.CallID, rv.HoldID)
		}
		// Same accounting as a capture, without any move: the cost counts in Spent
		// and stays in the escrow until the batch settle (T-235 K3).
		sh.Spent = addDecimal(sh.Spent, rv.Cost)
		if sh.Captures == nil {
			sh.Captures = map[string]string{}
		}
		sh.Captures[rv.CallID] = rv.Cost
		if rv.ReceiptID != "" {
			if sh.Receipts == nil {
				sh.Receipts = map[string]string{}
			}
			sh.Receipts[rv.ReceiptID] = rv.CallID
		}
		if sh.Reserved == nil {
			sh.Reserved = map[string]ReservationState{}
		}
		sh.Reserved[rv.CallID] = ReservationState{Cost: rv.Cost, ReceiptID: rv.ReceiptID, MaturesAtUnix: rv.MaturesAtUnix}
		if sh.Spent == sh.Cap {
			sh.Status = SpendStatusCapturedFull
		} else {
			sh.Status = SpendStatusCapturedPartial
		}
		s.SpendHolds[rv.HoldID] = sh

	case KindSpendDispute:
		var dp SpendDispute
		if err := json.Unmarshal(r.Payload, &dp); err != nil {
			return fmt.Errorf("spend_dispute: %w", err)
		}
		sh, ok := s.SpendHolds[dp.HoldID]
		if !ok {
			return fmt.Errorf("spend_dispute: unknown hold %q", dp.HoldID)
		}
		res, ok := sh.Reserved[dp.CallID]
		if !ok || res.ReceiptID != dp.ReceiptID {
			return fmt.Errorf("spend_dispute: no reservation for call %q receipt %q on hold %q", dp.CallID, dp.ReceiptID, dp.HoldID)
		}
		if res.Disputed {
			return fmt.Errorf("spend_dispute: call %q on hold %q already disputed", dp.CallID, dp.HoldID)
		}
		if res.Paid {
			return fmt.Errorf("spend_dispute: call %q on hold %q already paid", dp.CallID, dp.HoldID)
		}
		res.Disputed = true
		sh.Reserved[dp.CallID] = res
		sh.Spent = subDecimal(sh.Spent, res.Cost)
		// A closing hold stays closing (the refund is the batch's TokenTransfer and
		// the final status, if any, is its SpendSettle); an open hold's status
		// follows Spent as after a capture.
		if sh.Status != SpendStatusClosing {
			if sh.Spent == sh.Cap {
				sh.Status = SpendStatusCapturedFull
			} else {
				sh.Status = SpendStatusCapturedPartial
			}
		}
		s.SpendHolds[dp.HoldID] = sh

	case KindSpendSettleCapture:
		var sc SpendSettleCapture
		if err := json.Unmarshal(r.Payload, &sc); err != nil {
			return fmt.Errorf("spend_settle_capture: %w", err)
		}
		sh, ok := s.SpendHolds[sc.HoldID]
		if !ok {
			return fmt.Errorf("spend_settle_capture: unknown hold %q", sc.HoldID)
		}
		res, ok := sh.Reserved[sc.CallID]
		if !ok || res.ReceiptID != sc.ReceiptID || res.Cost != sc.Cost {
			return fmt.Errorf("spend_settle_capture: no reservation for call %q receipt %q cost %s on hold %q", sc.CallID, sc.ReceiptID, sc.Cost, sc.HoldID)
		}
		if res.Disputed || res.Paid {
			return fmt.Errorf("spend_settle_capture: call %q on hold %q is disputed or already paid", sc.CallID, sc.HoldID)
		}
		if sc.EscrowAddr != sh.EscrowAddr {
			return fmt.Errorf("spend_settle_capture: escrow %q is not hold %q's escrow", sc.EscrowAddr, sc.HoldID)
		}
		parts := [4][2]string{{sc.Burn, sc.BurnAddr}, {sc.Publisher, sc.PubAddr}, {sc.Host, sc.HostAddr}, {sc.ExpertAdvisor, sc.ExpertAdvisorAddr}}
		total := "0"
		for _, p := range parts {
			if strings.HasPrefix(p[0], "-") {
				return fmt.Errorf("spend_settle_capture: negative split part %s", p[0])
			}
			if p[0] != "" {
				total = addDecimal(total, p[0])
			}
		}
		if total != sc.Cost {
			return fmt.Errorf("spend_settle_capture: split parts sum to %s, cost is %s", total, sc.Cost)
		}
		// Move the split out of the escrow, as a one-phase capture does.
		for _, p := range parts {
			if p[0] == "" || p[0] == "0" {
				continue
			}
			if err := subFromBalance(s, sc.EscrowAddr, p[0]); err != nil {
				return fmt.Errorf("spend_settle_capture: %w", err)
			}
			if err := addToBalance(s, p[1], p[0]); err != nil {
				return fmt.Errorf("spend_settle_capture: %w", err)
			}
		}
		if sc.Burn != "" && sc.Burn != "0" {
			s.TotalSupply = subDecimal(s.TotalSupply, sc.Burn)
		}
		res.Paid = true
		sh.Reserved[sc.CallID] = res
		s.SpendHolds[sc.HoldID] = sh

	case KindSpendSettle:
		var st SpendSettle
		if err := json.Unmarshal(r.Payload, &st); err != nil {
			return fmt.Errorf("spend_settle: %w", err)
		}
		sh, ok := s.SpendHolds[st.HoldID]
		if !ok {
			return fmt.Errorf("spend_settle: unknown hold %q", st.HoldID)
		}
		sh.Status = st.Status
		s.SpendHolds[st.HoldID] = sh

	case KindSpendTicketIndex:
		var ti SpendTicketIndex
		if err := json.Unmarshal(r.Payload, &ti); err != nil {
			return fmt.Errorf("spend_ticket_index: %w", err)
		}
		if ti.TicketID == "" || ti.HoldID == "" || ti.ExpiresAtUnix == 0 {
			return fmt.Errorf("spend_ticket_index: ticket id, hold id and expiry are required")
		}
		if _, ok := s.SpendHolds[ti.HoldID]; !ok {
			return fmt.Errorf("spend_ticket_index: unknown hold %q", ti.HoldID)
		}
		// A ticket id is indexed once. The live path refuses a reused id before it
		// writes, so a second index record means the log was not written by it.
		if _, dup := s.SpendTickets[ti.TicketID]; dup {
			return fmt.Errorf("spend_ticket_index: ticket %q is already indexed", ti.TicketID)
		}
		s.SpendTickets[ti.TicketID] = SpendTicketState{
			TicketID: ti.TicketID, HoldID: ti.HoldID, ConnectionID: ti.ConnectionID,
			Resource: ti.Resource, Action: ti.Action, MaxSpendBaseUnits: ti.MaxSpendBaseUnits,
			ExpiresAtUnix: ti.ExpiresAtUnix, State: SpendTicketStateIssuing,
		}

	case KindSpendTicketSigned:
		var sg SpendTicketSigned
		if err := json.Unmarshal(r.Payload, &sg); err != nil {
			return fmt.Errorf("spend_ticket_signed: %w", err)
		}
		st, ok := s.SpendTickets[sg.TicketID]
		if !ok {
			return fmt.Errorf("spend_ticket_signed: unknown ticket %q", sg.TicketID)
		}
		if st.State != SpendTicketStateIssuing {
			return fmt.Errorf("spend_ticket_signed: ticket %q is %s, not %s", sg.TicketID, st.State, SpendTicketStateIssuing)
		}
		if sg.SignatureSHA256 == "" {
			return fmt.Errorf("spend_ticket_signed: signature digest is required")
		}
		st.State = SpendTicketStateIssued
		st.SignatureSHA256 = sg.SignatureSHA256
		s.SpendTickets[sg.TicketID] = st

	case KindStarterAllowance:
		var a StarterAllowance
		if err := json.Unmarshal(r.Payload, &a); err != nil {
			return fmt.Errorf("starter_allowance: %w", err)
		}
		if a.Developer == "" || a.AllowanceAddr == "" || a.Funder == "" {
			return fmt.Errorf("starter_allowance: developer, funder and allowance address are required")
		}
		// A developer is seeded once. The live path refuses a second grant before
		// it writes, so a second record means the log was not written by it.
		if _, seeded := s.Starters[a.Developer]; seeded {
			return fmt.Errorf("starter_allowance: %q is already seeded", a.Developer)
		}
		// The debit is checked first, so a short funder changes nothing.
		if err := subFromBalance(s, a.Funder, a.Amount); err != nil {
			return fmt.Errorf("starter_allowance: %w", err)
		}
		if err := addToBalance(s, a.AllowanceAddr, a.Amount); err != nil {
			return fmt.Errorf("starter_allowance: %w", err)
		}
		if s.Starters == nil {
			s.Starters = map[string]StarterState{}
		}
		s.Starters[a.Developer] = StarterState{
			AllowanceAddr: a.AllowanceAddr, Funder: a.Funder, Amount: a.Amount,
		}

	case KindBootnodeAttester:
		var a BootnodeAttester
		if err := json.Unmarshal(r.Payload, &a); err != nil {
			return fmt.Errorf("bootnode_attester: %w", err)
		}
		if a.Address == "" || a.PublicKey == "" || a.EnrollNonce == "" {
			return fmt.Errorf("bootnode_attester: address, public key and enroll nonce are required")
		}
		// T-354: a revoked address never enrolls again.
		if _, revoked := s.RevokedAttesters[a.Address]; revoked {
			return fmt.Errorf("bootnode_attester: %q is revoked", a.Address)
		}
		// One enrollment enrolls once: the live path refuses a used nonce before
		// it writes, so a second record with the same nonce was not written by it.
		for _, have := range s.Attesters {
			if have.EnrollNonce == a.EnrollNonce {
				return fmt.Errorf("bootnode_attester: enroll nonce %q already used", a.EnrollNonce)
			}
		}
		if s.Attesters == nil {
			s.Attesters = map[string]BootnodeAttester{}
		}
		s.Attesters[a.Address] = a

	case KindBootnodeRevoke:
		var rv BootnodeRevocation
		if err := json.Unmarshal(r.Payload, &rv); err != nil {
			return fmt.Errorf("bootnode_attester_revoke: %w", err)
		}
		if rv.Address == "" || rv.RevokeNonce == "" {
			return fmt.Errorf("bootnode_attester_revoke: address and revoke nonce are required")
		}
		// The live path writes one record per address: a second one was not written by it.
		if _, revoked := s.RevokedAttesters[rv.Address]; revoked {
			return fmt.Errorf("bootnode_attester_revoke: %q already revoked", rv.Address)
		}
		if s.RevokedAttesters == nil {
			s.RevokedAttesters = map[string]BootnodeRevocation{}
		}
		delete(s.Attesters, rv.Address)
		s.RevokedAttesters[rv.Address] = rv

	case KindSignedNonce:
		var sn SignedNonce
		if err := json.Unmarshal(r.Payload, &sn); err != nil {
			return fmt.Errorf("signed_nonce: %w", err)
		}
		if len(sn.Keys) == 0 || sn.ExpiresAtUnix == 0 {
			return fmt.Errorf("signed_nonce: keys and expiry are required")
		}
		// Check everything before changing anything: a key is still consumed
		// while its window has not closed at the record's write time.
		for _, k := range sn.Keys {
			if k == "" {
				return fmt.Errorf("signed_nonce: empty key")
			}
			if exp, used := s.SignedNonces[k]; used && exp >= sn.NowUnix {
				return fmt.Errorf("signed_nonce: %q already consumed", k)
			}
		}
		if s.SignedNonces == nil {
			s.SignedNonces = map[string]uint64{}
		}
		for k, exp := range s.SignedNonces {
			if exp < sn.NowUnix {
				delete(s.SignedNonces, k)
			}
		}
		for _, k := range sn.Keys {
			s.SignedNonces[k] = sn.ExpiresAtUnix
		}

	default:
		return fmt.Errorf("ledger: unknown record kind %q (refusing to guess)", r.Kind)
	}
	return nil
}

// Replay builds state from records from scratch.
func Replay(records []Record) (*State, error) {
	s := NewState()
	for _, r := range records {
		if err := applyRecord(s, r, false); err != nil {
			return nil, fmt.Errorf("replay seq %d: %w", r.Seq, err)
		}
	}
	return s, nil
}

// maxAmountDigits bounds an amount to the uint256 width (78 decimal digits).
const maxAmountDigits = 78

// parseAmount accepts only a plain unsigned decimal integer for token_mint and
// token_burn: digits only, no sign, no exponent, no decimal point, no spaces,
// at most maxAmountDigits. Anything else is refused (T-1016).
//
// Leading zeros are accepted and read as decimal: "007" is 7 (canonical-form
// ruling, T-1016: accepted and documented, not refused). They count toward the
// maxAmountDigits limit, so a padded amount longer than 78 characters is refused.
func parseAmount(v string) (*big.Int, error) {
	// Errors never echo v: a refused amount may be attacker-chosen or large.
	if v == "" {
		return nil, fmt.Errorf("amount is empty")
	}
	if len(v) > maxAmountDigits {
		return nil, fmt.Errorf("amount has %d digits, max %d", len(v), maxAmountDigits)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return nil, fmt.Errorf("amount is not an unsigned decimal integer")
		}
	}
	n, ok := new(big.Int).SetString(v, 10)
	if !ok {
		return nil, fmt.Errorf("amount is not an unsigned decimal integer")
	}
	return n, nil
}

// applyMint checks every condition before it mutates state, so a refused mint
// leaves the state exactly as it was. A zero mint takes the same write path as
// before T-1016 (it stores "0" for the recipient), so the state root of an
// existing log with zero records is unchanged.
func applyMint(s *State, m TokenMint) error {
	amt, err := parseAmount(m.Amount)
	if err != nil {
		return err
	}
	total, err := parseBalance(s.TotalSupply)
	if err != nil {
		return err
	}
	next := new(big.Int).Add(total, amt)
	if s.MaxSupply != "" {
		capN, err := parseBig("max supply", s.MaxSupply)
		if err != nil {
			return err
		}
		if next.Cmp(capN) > 0 {
			return fmt.Errorf("mint of %s takes supply to %s, above cap %s", amt, next, capN)
		}
	}
	bal, err := parseBalance(s.Balances[m.To])
	if err != nil {
		return err
	}
	s.Balances[m.To] = new(big.Int).Add(bal, amt).String()
	s.TotalSupply = next.String()
	return nil
}

// applyBurn checks amount, balance and total supply before it mutates state.
// A zero burn takes the same write path as before T-1016, keeping replay identical.
func applyBurn(s *State, b TokenBurn) error {
	amt, err := parseAmount(b.Amount)
	if err != nil {
		return err
	}
	total, err := parseBalance(s.TotalSupply)
	if err != nil {
		return err
	}
	if amt.Cmp(total) > 0 {
		return fmt.Errorf("burn of %s exceeds total supply %s", amt, total)
	}
	bal, err := parseBalance(s.Balances[b.From])
	if err != nil {
		return err
	}
	if amt.Cmp(bal) > 0 {
		return fmt.Errorf("insufficient balance for %s: have %s, need %s", b.From, bal, amt)
	}
	s.Balances[b.From] = new(big.Int).Sub(bal, amt).String()
	s.TotalSupply = new(big.Int).Sub(total, amt).String()
	return nil
}

// strictAmount validates a money-moving field of a LIVE record before any state
// moves. Replay (live=false) skips it entirely, so a historic record replays
// exactly as HEAD did, whatever its amount.
func strictAmount(v string, live bool) error {
	if !live {
		return nil
	}
	_, err := parseAmount(v)
	return err
}

// parseBalance reads a stored balance; an absent entry is zero.
func parseBalance(v string) (*big.Int, error) {
	if v == "" {
		return new(big.Int), nil
	}
	return parseBig("balance", v)
}

func addToBalance(s *State, address, amount string) error {
	s.Balances[address] = addDecimal(s.Balances[address], amount)
	return nil
}

func subFromBalance(s *State, address, amount string) error {
	current := s.Balances[address]
	if current == "" {
		current = "0"
	}
	next := subDecimal(current, amount)
	if next[0] == '-' {
		return fmt.Errorf("insufficient balance for %s: have %s", address, current)
	}
	s.Balances[address] = next
	return nil
}

func addDecimal(a, b string) string {
	return decimal(a, b, func(x, y *big.Int) *big.Int { return new(big.Int).Add(x, y) })
}

func subDecimal(a, b string) string {
	return decimal(a, b, func(x, y *big.Int) *big.Int { return new(big.Int).Sub(x, y) })
}

func decimal(a, b string, op func(*big.Int, *big.Int) *big.Int) string {
	x, ok := new(big.Int).SetString(zeroIfEmpty(a), 10)
	if !ok {
		return "0"
	}
	y, ok := new(big.Int).SetString(zeroIfEmpty(b), 10)
	if !ok {
		return x.String()
	}
	return op(x, y).String()
}

func zeroIfEmpty(v string) string {
	if v == "" {
		return "0"
	}
	return v
}

// ensureOptionalMaps gives the omitempty maps (Bonds, SpendHolds, Starters,
// SpendTickets) an empty value when a decoded state left them nil, so the first
// record that writes one never panics. The state root is unchanged: omitempty
// encodes a nil map and an empty map the same way (both are left out).
func ensureOptionalMaps(s *State) {
	if s.Bonds == nil {
		s.Bonds = map[string]BondState{}
	}
	if s.SpendHolds == nil {
		s.SpendHolds = map[string]SpendState{}
	}
	if s.Starters == nil {
		s.Starters = map[string]StarterState{}
	}
	if s.SpendTickets == nil {
		s.SpendTickets = map[string]SpendTicketState{}
	}
	if s.ResourceSeqs == nil {
		s.ResourceSeqs = map[string]ResourceSeqState{}
	}
}

// applySignedCaptureBinding mirrors the live signed-receipt capture checks
// (token/spendreceipt_signed.go) on replay: the ticket must be issued for this
// hold, the captured total must stay within its max spend, and the resource's
// record seq may not roll back. On success it raises the ticket's captured
// total and the resource's seq.
func applySignedCaptureBinding(s *State, c SpendCapture) error {
	t, ok := s.SpendTickets[c.TicketID]
	if !ok || t.State != SpendTicketStateIssued {
		return fmt.Errorf("spend_capture: ticket %q is not issued", c.TicketID)
	}
	if t.HoldID != c.HoldID {
		return fmt.Errorf("spend_capture: ticket %q belongs to hold %q, not %q", c.TicketID, t.HoldID, c.HoldID)
	}
	if c.ResourceID == "" || c.ResourceID != t.Resource || c.RecordSHA256 == "" {
		return fmt.Errorf("spend_capture: ticket %q: directory record binding is incomplete", c.TicketID)
	}
	captured := addDecimal(t.CapturedBaseUnits, c.Cost)
	if cmpDecimal(captured, t.MaxSpendBaseUnits) > 0 {
		return fmt.Errorf("spend_capture: ticket %q: captured %s above max spend %s", c.TicketID, captured, t.MaxSpendBaseUnits)
	}
	if prev, ok := s.ResourceSeqs[c.ResourceID]; ok {
		if c.ResourceSeq < prev.Seq || (c.ResourceSeq == prev.Seq && c.RecordSHA256 != prev.RecordSHA256) {
			return fmt.Errorf("spend_capture: resource %q record seq %d rolls back seq %d", c.ResourceID, c.ResourceSeq, prev.Seq)
		}
	}
	t.CapturedBaseUnits = captured
	s.SpendTickets[c.TicketID] = t
	s.ResourceSeqs[c.ResourceID] = ResourceSeqState{Seq: c.ResourceSeq, RecordSHA256: c.RecordSHA256}
	return nil
}

// cmpDecimal compares two base-10 integer strings (empty means zero). An
// unparsable value compares as above the other, so a corrupt record fails closed.
func cmpDecimal(a, b string) int {
	x, okA := new(big.Int).SetString(zeroIfEmpty(a), 10)
	y, okB := new(big.Int).SetString(zeroIfEmpty(b), 10)
	if !okA || !okB {
		return 1
	}
	return x.Cmp(y)
}
