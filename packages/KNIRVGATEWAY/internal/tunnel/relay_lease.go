package tunnel

// Lease admission on the public relay (T-232 W4 = design v2 G1b). A relay message
// may carry a LeaseID: it SELECTS a DVE lease, it is not a credential. The
// root-signed resource ticket must then name exactly the lease resource
//
//	<lease_resource_prefix><targetPeerId>/lease/<leaseId>
//
// with the lease action; the gate checks it like any relay ticket (signature,
// window, chain, audience, connection, holder proof, single use).
//
// Hard lines:
//   - Lease admission is OFF by default (LeaseAdmission.Enabled false). While it
//     is off a message carrying a LeaseID is REFUSED (ErrLeaseAdmissionOff); it is
//     never treated as a plain relay.
//   - It may be switched on only after the Oracle refuses to sign a lease ticket
//     for a rental that is unknown, not active, or drawn on another spend hold
//     (card O-L1). Until then a lease ticket proves only that an internal-token
//     caller with some open spend hold asked for it. The switch is gateway
//     configuration (KNIRV_GATEWAY_LEASE_ADMISSION), set by the owner/SUP.
//   - The optional live check (LeaseCheckURL) reads the Oracle rental record on
//     every lease admission and refuses unless its status is "active". Any error
//     refuses (fail closed). The Oracle rental read is an internal route
//     (checkInternalServiceToken), so the check sends X-KNIRV-Internal-Token, only
//     to the pinned https/loopback base (redirects are never followed); a check
//     URL without a token is refused at configuration time. The token is never
//     logged or put in an error. It runs only after the gate admitted the ticket, so
//     an unauthenticated request never makes the gateway call the Oracle; a
//     refusal by the live check has consumed the ticket's use.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultLeaseResourcePrefix and DefaultLeaseAction are the built-in lease
	// scope (design v1 §4, confirmed under owner OQ-37 A).
	DefaultLeaseResourcePrefix = "knirv://dve/"
	DefaultLeaseAction         = "use"
	// LegacyLeaseResourcePrefix is the pre-rename default (Stem -> DVE, T-839).
	// Tickets already issued under it are still ACCEPTED on read when the
	// configured prefix is the default; new leases are always written under
	// DefaultLeaseResourcePrefix. Stored data is not rewritten.
	LegacyLeaseResourcePrefix = "knirv://stem/"

	leaseCheckTimeout  = 3 * time.Second
	leaseCheckMaxBody  = 64 << 10
	leaseRentalPath    = "/oracle/v3/rental/"
	leaseRentalActive  = "active"
	maxLeaseCheckURLen = 512

	// internalTokenHeader is the header the Oracle's internal routes check
	// (KNIRVORACLE routes/skill_economics.go checkInternalServiceToken).
	internalTokenHeader = "X-KNIRV-Internal-Token"
)

var (
	// ErrLeaseAdmissionOff refuses a message that carries a LeaseID while lease
	// admission is off (the default).
	ErrLeaseAdmissionOff = errors.New("lease admission not enabled")
	// ErrLeaseSelectorInvalid refuses a target peer id or lease id outside
	// leaseSelectorPattern (no '/', so the composed resource is unambiguous).
	ErrLeaseSelectorInvalid = errors.New("lease selector is not a valid id")
	// ErrLeaseAdmissionConfig is returned by SetLeaseAdmission for an unusable
	// configuration; lease admission then stays as it was (off by default).
	ErrLeaseAdmissionConfig = errors.New("lease admission configuration is not usable")
	// ErrLeaseNotActive refuses a lease the live check did not confirm as active
	// (unknown rental, other status, Oracle unreachable or malformed answer).
	ErrLeaseNotActive = errors.New("lease is not active (live check)")
)

// leaseSelectorPattern bounds both the target peer id and the lease id of a
// lease request (design v2 G1b step 1). libp2p base58 ids fit it.
var leaseSelectorPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// LeaseAdmission is the gateway's lease admission configuration. The zero value
// is "off". Empty prefix/action take the defaults.
type LeaseAdmission struct {
	// Enabled switches lease admission on. Default false. Requires O-L1 live.
	Enabled bool
	// ResourcePrefix is the lease resource prefix (default knirv://dve/).
	ResourcePrefix string
	// Action is the lease action (default use).
	Action string
	// CheckURL, when set, is the Oracle base URL for the live rental check:
	// https, or http to a loopback host only. Empty = no live check.
	CheckURL string
	// CheckToken is the internal service token sent to the Oracle rental read
	// (KNIRV_INTERNAL_AUTH_TOKEN). Required when CheckURL is set. Never logged.
	CheckToken string
}

type leaseState struct {
	adm     LeaseAdmission
	checker *leaseChecker
}

func (a LeaseAdmission) withDefaults() (LeaseAdmission, error) {
	if a.ResourcePrefix == "" {
		a.ResourcePrefix = DefaultLeaseResourcePrefix
	}
	if a.Action == "" {
		a.Action = DefaultLeaseAction
	}
	if len(a.ResourcePrefix) > maxRelayScopeLen || len(a.Action) > maxRelayScopeLen {
		return LeaseAdmission{}, ErrLeaseAdmissionConfig
	}
	// The prefix ends the resource's authority/path part, so it must end in '/'.
	if !strings.HasSuffix(a.ResourcePrefix, "/") {
		return LeaseAdmission{}, fmt.Errorf("%w: lease resource prefix must end in '/'", ErrLeaseAdmissionConfig)
	}
	return a, nil
}

// SetLeaseAdmission installs the lease admission configuration. An unusable
// configuration is refused with an error wrapping ErrLeaseAdmissionConfig and
// changes nothing.
func (tm *TunnelManager) SetLeaseAdmission(a LeaseAdmission) error {
	full, err := a.withDefaults()
	if err != nil {
		return err
	}
	st := &leaseState{adm: full}
	if full.CheckURL != "" {
		c, err := newLeaseChecker(full.CheckURL, full.CheckToken)
		if err != nil {
			return err
		}
		st.checker = c
	}
	tm.mu.Lock()
	tm.lease = st
	tm.mu.Unlock()
	return nil
}

func (tm *TunnelManager) getLease() *leaseState {
	tm.mu.RLock()
	defer tm.mu.RUnlock()
	return tm.lease
}

// leaseScope returns the resource and action a lease message's ticket must
// cover, or an error when lease admission is off or the selector is invalid.
func (tm *TunnelManager) leaseScope(msg *RelayMessage) (*leaseState, string, string, error) {
	ls := tm.getLease()
	if ls == nil || !ls.adm.Enabled {
		return nil, "", "", ErrLeaseAdmissionOff
	}
	if !leaseSelectorPattern.MatchString(msg.TargetPeerID) || !leaseSelectorPattern.MatchString(msg.LeaseID) {
		return nil, "", "", ErrLeaseSelectorInvalid
	}
	return ls, leaseResource(ls.adm.ResourcePrefix, msg), ls.adm.Action, nil
}

// leaseResource composes <prefix><targetPeerId>/lease/<leaseId>. The selector
// fields are already validated by leaseSelectorPattern (no '/').
func leaseResource(prefix string, msg *RelayMessage) string {
	return prefix + msg.TargetPeerID + "/lease/" + msg.LeaseID
}

// leaseTicketResource picks the resource the gate must match for a lease message
// whose ticket names ticketResource. The new prefix is the default. The legacy
// composed resource is accepted only when the ticket names it EXACTLY and the
// configured prefix is the default, so a legacy stored lease still matches,
// renews and revokes. Any other string (lookalikes such as knirv://stemx/ or
// knirv://dvex/) gets the new resource and is refused by the gate's exact match.
// The gate still verifies the signature over whichever resource is chosen.
func leaseTicketResource(ls *leaseState, msg *RelayMessage, ticketResource string) string {
	current := leaseResource(ls.adm.ResourcePrefix, msg)
	if ls.adm.ResourcePrefix == DefaultLeaseResourcePrefix {
		legacy := leaseResource(LegacyLeaseResourcePrefix, msg)
		if ticketResource == legacy {
			return legacy
		}
	}
	return current
}

// leaseChecker reads the Oracle rental record (GET <base>/oracle/v3/rental/<id>)
// with the internal service token.
type leaseChecker struct {
	base   string
	token  string
	client *http.Client
}

func newLeaseChecker(raw, token string) (*leaseChecker, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("%w: lease check url needs the internal service token (KNIRV_INTERNAL_AUTH_TOKEN)", ErrLeaseAdmissionConfig)
	}
	if len(raw) > maxLeaseCheckURLen {
		return nil, fmt.Errorf("%w: lease check url too long", ErrLeaseAdmissionConfig)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: lease check url must be an absolute http(s) url without credentials, query or fragment", ErrLeaseAdmissionConfig)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, fmt.Errorf("%w: plain http lease check url must be loopback", ErrLeaseAdmissionConfig)
		}
	default:
		return nil, fmt.Errorf("%w: lease check url scheme must be https (or http to loopback)", ErrLeaseAdmissionConfig)
	}
	return &leaseChecker{
		base:  strings.TrimRight(u.String(), "/"),
		token: token,
		client: &http.Client{
			Timeout: leaseCheckTimeout,
			// Pinned: never follow a redirect to another host or scheme.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// checkActive returns nil only when the Oracle answers 200 with a rental record
// for leaseID whose status is "active". Every other outcome is ErrLeaseNotActive.
func (c *leaseChecker) checkActive(leaseID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), leaseCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+leaseRentalPath+url.PathEscape(leaseID), nil)
	if err != nil {
		return ErrLeaseNotActive
	}
	req.Header.Set(internalTokenHeader, c.token)
	resp, err := c.client.Do(req)
	if err != nil {
		return ErrLeaseNotActive
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrLeaseNotActive
	}
	var view struct {
		RentalID string `json:"rental_id"`
		Status   string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, leaseCheckMaxBody)).Decode(&view); err != nil {
		return ErrLeaseNotActive
	}
	if view.RentalID != leaseID || view.Status != leaseRentalActive {
		return ErrLeaseNotActive
	}
	return nil
}
