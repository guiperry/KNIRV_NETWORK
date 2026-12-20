// Package frontdoor is the per-app loopback listener in front of a child
// service (T-687, spec C2.3). It enforces:
//
//   - a Host-header allow-list (blocks DNS rebinding); default 127.0.0.1 and
//     localhost only, configurable;
//   - a per-launch session cookie with a per-app cookie name. The session
//     token is generated at New, kept in memory only and never written to
//     disk; every launch gets a new one;
//   - stripping of the inbound Authorization header and of the front-door
//     cookie before forwarding, then injection of the service's own bearer
//     token toward the upstream.
package frontdoor

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
)

// ExchangePath is the path a launcher opens once, with ?token=<session token>,
// to receive the session cookie. It is never forwarded upstream.
const ExchangePath = "/_frontdoor/session"

// DefaultAllowedHosts is used when Config.AllowedHosts is empty.
var DefaultAllowedHosts = []string{"127.0.0.1", "localhost"}

var appNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Config describes one app's front door. Zero values pick defaults where
// noted; everything else is required.
type Config struct {
	// App is the per-app name. It selects the cookie name
	// ("knirv_fd_<App>") so two apps on one host never share a cookie.
	App string
	// Upstream is the service's loopback base URL, e.g. http://127.0.0.1:8082.
	Upstream *url.URL
	// UpstreamToken, if non-empty, is sent to Upstream as
	// "Authorization: Bearer <UpstreamToken>". Inbound Authorization is always
	// dropped.
	UpstreamToken string
	// AllowedHosts is the Host-header hostname allow-list. Empty means
	// DefaultAllowedHosts. Entries are bare hostnames: no port, no wildcard.
	AllowedHosts []string
}

// FrontDoor is an http.Handler guarding one upstream service.
type FrontDoor struct {
	cookieName   string
	sessionToken string
	allowed      map[string]struct{}
	proxy        *httputil.ReverseProxy
}

// New validates cfg, generates a fresh per-launch session token in memory,
// and returns the front door.
func New(cfg Config) (*FrontDoor, error) {
	if !appNameRE.MatchString(cfg.App) {
		return nil, errors.New("frontdoor: app name must match [a-z0-9][a-z0-9-]{0,62}")
	}
	if cfg.Upstream == nil || (cfg.Upstream.Scheme != "http" && cfg.Upstream.Scheme != "https") || cfg.Upstream.Host == "" {
		return nil, errors.New("frontdoor: upstream must be an absolute http or https URL")
	}
	hosts := cfg.AllowedHosts
	if len(hosts) == 0 {
		hosts = DefaultAllowedHosts
	}
	allowed := make(map[string]struct{}, len(hosts))
	for _, h := range hosts {
		if h == "" || h != strings.ToLower(h) || strings.ContainsAny(h, "*?:/ ") {
			return nil, fmt.Errorf("frontdoor: invalid allowed host %q (bare lowercase hostname, no port, no wildcard)", h)
		}
		allowed[h] = struct{}{}
	}
	token, err := newSessionToken()
	if err != nil {
		return nil, err
	}
	fd := &FrontDoor{
		cookieName:   "knirv_fd_" + cfg.App,
		sessionToken: token,
		allowed:      allowed,
	}
	fd.proxy = &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			r.URL.Scheme = cfg.Upstream.Scheme
			r.URL.Host = cfg.Upstream.Host
			r.URL.Path, r.URL.RawPath = joinPath(cfg.Upstream.Path, r.URL.Path), ""
			r.Host = cfg.Upstream.Host
			r.Header.Del("Authorization")
			r.Header = stripCookie(r.Header, fd.cookieName)
			if cfg.UpstreamToken != "" {
				r.Header.Set("Authorization", "Bearer "+cfg.UpstreamToken)
			}
		},
	}
	return fd, nil
}

// SessionToken returns the current per-launch session token. The launcher
// hands it to the browser once via ExchangePath. It is memory-only.
func (fd *FrontDoor) SessionToken() string { return fd.sessionToken }

// CookieName returns the per-app session cookie name.
func (fd *FrontDoor) CookieName() string { return fd.cookieName }

// ServeHTTP applies, in order: Host allow-list, session exchange, session
// cookie check, then proxying with Authorization stripped and the upstream
// token injected.
func (fd *FrontDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !fd.hostAllowed(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	if r.URL.Path == ExchangePath {
		fd.exchange(w, r)
		return
	}
	if !fd.sessionOK(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	fd.proxy.ServeHTTP(w, r)
}

func (fd *FrontDoor) exchange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	got := r.URL.Query().Get("token")
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(fd.sessionToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     fd.cookieName,
		Value:    fd.sessionToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusFound)
}

func (fd *FrontDoor) sessionOK(r *http.Request) bool {
	c, err := r.Cookie(fd.cookieName)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(fd.sessionToken)) == 1
}

// hostAllowed compares the hostname part of the Host header (port ignored)
// against the allow-list. Anything unparseable is refused.
func (fd *FrontDoor) hostAllowed(hostHeader string) bool {
	host := hostHeader
	if h, _, err := net.SplitHostPort(hostHeader); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	_, ok := fd.allowed[host]
	return ok
}

// stripCookie returns h with the named cookie removed from every Cookie
// header. Other cookies pass through so the service keeps its own state.
func stripCookie(h http.Header, name string) http.Header {
	vals := h.Values("Cookie")
	if len(vals) == 0 {
		return h
	}
	h.Del("Cookie")
	for _, v := range vals {
		var kept []string
		for _, part := range strings.Split(v, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, _, _ := strings.Cut(part, "=")
			if strings.TrimSpace(k) == name {
				continue
			}
			kept = append(kept, part)
		}
		if len(kept) > 0 {
			h.Add("Cookie", strings.Join(kept, "; "))
		}
	}
	return h
}

func joinPath(base, p string) string {
	if base == "" || base == "/" {
		return p
	}
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(p, "/")
}

func newSessionToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("frontdoor: session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
