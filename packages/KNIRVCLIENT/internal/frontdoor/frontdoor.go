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

	"knirv-installer/internal/arenahome"
	"knirv-installer/pkg/lessons"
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
	// Routes sends path prefixes to other upstreams (T-659 C3.5). The first
	// route whose Prefix matches the request path wins; requests that match no
	// route go to Upstream. Session and Host checks apply to all routes.
	Routes []Route
}

// Route maps a path prefix to its own loopback upstream.
type Route struct {
	// Prefix must start and end with "/", e.g. "/api/" or "/svc/mcp/".
	Prefix string
	// Upstream is the route's absolute http or https base URL.
	Upstream *url.URL
	// UpstreamToken is sent to this route's upstream as a bearer token.
	UpstreamToken string
	// StripPrefix removes Prefix before forwarding, so "/svc/mcp/x" reaches the
	// upstream as "/x". Without it the full path is forwarded.
	StripPrefix bool
}

// routeProxy is one compiled Route.
type routeProxy struct {
	prefix string
	proxy  *httputil.ReverseProxy
}

// localRoute is an in-process handler mounted by MountLocal.
type localRoute struct {
	prefix string
	h      http.Handler
}

// FrontDoor is an http.Handler guarding one upstream service.
type FrontDoor struct {
	cookieName   string
	sessionToken string
	allowed      map[string]struct{}
	proxy        *httputil.ReverseProxy
	routes       []routeProxy
	local        []localRoute
}

// makeProxy builds a reverse proxy to base. strip is the prefix removed from
// the inbound path ("" for none). Inbound Authorization and the front-door
// cookie are dropped; token, if set, is injected as the bearer token.
func makeProxy(cookieName string, base *url.URL, token, strip string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			path := r.URL.Path
			if strip != "" {
				path = "/" + strings.TrimPrefix(path, strip)
			}
			r.URL.Scheme = base.Scheme
			r.URL.Host = base.Host
			r.URL.Path, r.URL.RawPath = joinPath(base.Path, path), ""
			r.Host = base.Host
			r.Header.Del("Authorization")
			r.Header = stripCookie(r.Header, cookieName)
			if token != "" {
				r.Header.Set("Authorization", "Bearer "+token)
			}
		},
	}
}

// validateUpstream checks an upstream URL is absolute http or https.
func validateUpstream(u *url.URL) error {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("frontdoor: upstream must be an absolute http or https URL")
	}
	return nil
}

// New validates cfg, generates a fresh per-launch session token in memory,
// and returns the front door.
func New(cfg Config) (*FrontDoor, error) {
	if !appNameRE.MatchString(cfg.App) {
		return nil, errors.New("frontdoor: app name must match [a-z0-9][a-z0-9-]{0,62}")
	}
	if err := validateUpstream(cfg.Upstream); err != nil {
		return nil, err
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
	fd.proxy = makeProxy(fd.cookieName, cfg.Upstream, cfg.UpstreamToken, "")
	for _, rt := range cfg.Routes {
		if !strings.HasPrefix(rt.Prefix, "/") || !strings.HasSuffix(rt.Prefix, "/") {
			return nil, fmt.Errorf("frontdoor: route prefix %q must start and end with /", rt.Prefix)
		}
		if err := validateUpstream(rt.Upstream); err != nil {
			return nil, err
		}
		strip := ""
		if rt.StripPrefix {
			strip = rt.Prefix
		}
		fd.routes = append(fd.routes, routeProxy{
			prefix: rt.Prefix,
			proxy:  makeProxy(fd.cookieName, rt.Upstream, rt.UpstreamToken, strip),
		})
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
	for _, lr := range fd.local {
		if strings.HasPrefix(r.URL.Path, lr.prefix) {
			lr.h.ServeHTTP(w, r)
			return
		}
	}
	for _, rt := range fd.routes {
		if strings.HasPrefix(r.URL.Path, rt.prefix) {
			rt.proxy.ServeHTTP(w, r)
			return
		}
	}
	fd.proxy.ServeHTTP(w, r)
}

// MountLocal serves prefix from h in this process. Local mounts sit behind the same Host and session
// checks as the proxied routes and are matched before them. prefix must start and end with "/". h
// receives the full request path. Call it before the front door starts serving.
func (fd *FrontDoor) MountLocal(prefix string, h http.Handler) error {
	if !strings.HasPrefix(prefix, "/") || !strings.HasSuffix(prefix, "/") {
		return fmt.Errorf("frontdoor: local prefix %q must start and end with /", prefix)
	}
	if h == nil {
		return errors.New("frontdoor: local handler is nil")
	}
	fd.local = append(fd.local, localRoute{prefix: prefix, h: h})
	return nil
}

// MountArenaHome mounts the Home API (arenahome.Prefix) on this front door, backed by b. The Home
// API's own session check is this front door's cookie check, so the cookie is required here too.
func (fd *FrontDoor) MountArenaHome(b arenahome.Backend) error {
	return fd.MountLocal(arenahome.Prefix+"/", arenahome.Handler(arenahome.Config{
		Backend:      b,
		SessionCheck: fd.sessionOK,
	}))
}

// MountLessons mounts the lesson API (lessons.Prefix, PM3.3) on this front door, backed by s. The
// lesson API's own session check is this front door's cookie check, so the cookie is required too.
func (fd *FrontDoor) MountLessons(s *lessons.Store) error {
	return fd.MountLocal(lessons.Prefix+"/", lessons.Handler(lessons.Config{
		Store:        s,
		SessionCheck: fd.sessionOK,
	}))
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
