package config

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// bindLiteralRE matches a string literal that is a public bind on its own,
// without reaching a listen call: ":8080", ":%d", "0.0.0.0:3478", "[::]:3478",
// "0:9999". Anything that reaches a listen call is judged by scanFile instead.
var bindLiteralRE = regexp.MustCompile(`^(:(\d+|%[dsv])|(0\.0\.0\.0|\[::\]|0):[\d%])`)

// libp2pPublicMultiaddrRE matches a libp2p multiaddr that binds all interfaces.
var libp2pPublicMultiaddrRE = regexp.MustCompile(`^/ip[46]/(0\.0\.0\.0|::)(/|$)`)

// verbRE matches fmt verbs (and the %% escape) in a Sprintf format.
var verbRE = regexp.MustCompile(`%%|%[-+# 0-9.*]*[a-zA-Z]`)

// listenAddrFuncs are net-package calls whose second argument is a local
// address. Resolve* is included because its result is what Listen* binds.
var listenAddrFuncs = map[string]bool{
	"Listen": true, "ListenPacket": true, "ListenTCP": true, "ListenUDP": true,
	"ResolveTCPAddr": true, "ResolveUDPAddr": true,
}

// dynamic stands for a part of an address the scanner cannot evaluate
// statically: a parameter, a field, a call other than fmt.Sprintf.
const dynamic = "\x00"

// scanPublicBinds walks the given directories under root (skipping tests,
// vendor and testdata) and returns, per module-relative file, the source lines
// that name an all-interface bind. Go files are parsed with go/parser, so
// concatenation ("":"+p"), fmt.Sprintf formats and a local variable holding the
// address are all judged. See scanFile for what remains invisible.
func scanPublicBinds(root string, dirs ...string) (map[string][]string, error) {
	hits := map[string][]string{}
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(path string, de fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if de.IsDir() {
				switch de.Name() {
				case "vendor", "testdata":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			lines, err := scanFile(path, data)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			src := strings.Split(string(data), "\n")
			for _, n := range lines {
				hits[rel] = append(hits[rel], strings.TrimSpace(src[n-1]))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return hits, nil
}

// scanFile returns the 1-based line numbers in one Go file that name a public
// bind. It finds:
//   - net.Listen / ListenPacket / ListenTCP / ListenUDP / ResolveTCPAddr /
//     ResolveUDPAddr whose address argument is all-interface;
//   - &http.Server{Addr: ...} with an all-interface Addr;
//   - libp2p.ListenAddrStrings with an all-interface multiaddr;
//   - any other string literal that is itself a public bind (bindLiteralRE).
//
// Addresses are folded to every string they can take: literals, "+"
// concatenation, fmt.Sprintf formats, and identifiers resolved to the values
// assigned to them in the same function (one level, cycles cut at depth 4).
// Not seen: binds built by other functions or struct fields, addresses held in
// parameters, and listeners created through other packages' APIs. Those are
// checked only if their literal form matches bindLiteralRE.
func scanFile(path string, data []byte) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	mark := func(p token.Pos) { seen[fset.Position(p).Line] = true }

	for _, decl := range f.Decls {
		sc := &bindScanner{defs: map[string][]ast.Expr{}}
		if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
			sc.collect(fd.Body)
		} else {
			sc.collect(decl)
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if pkg, ok := sel.X.(*ast.Ident); ok {
						switch {
						case pkg.Name == "net" && listenAddrFuncs[sel.Sel.Name] && len(x.Args) >= 2:
							if sc.publicHostPort(x.Args[1]) {
								mark(x.Pos())
							}
						case pkg.Name == "libp2p" && sel.Sel.Name == "ListenAddrStrings":
							for _, a := range x.Args {
								for _, s := range sc.values(a, 0) {
									if libp2pPublicMultiaddrRE.MatchString(s) {
										mark(x.Pos())
									}
								}
							}
						}
					}
				}
			case *ast.CompositeLit:
				if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Server" {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "http" {
						for _, elt := range x.Elts {
							kv, ok := elt.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Addr" && sc.publicHostPort(kv.Value) {
								mark(kv.Pos())
							}
						}
					}
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					if s, err := strconvUnquote(x.Value); err == nil && bindLiteralRE.MatchString(s) {
						mark(x.Pos())
					}
				}
			}
			return true
		})
	}
	lines := make([]int, 0, len(seen))
	for n := range seen {
		lines = append(lines, n)
	}
	sort.Ints(lines)
	return lines, nil
}

// bindScanner holds the value assignments of one function (or top-level
// declaration) so an identifier used as an address can be resolved.
type bindScanner struct {
	defs map[string][]ast.Expr
}

// collect records `name := expr` and `var name = expr` pairs under n. Multi-value
// assignments such as `addr, err := f()` are skipped: their values are unknown.
func (sc *bindScanner) collect(n ast.Node) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						sc.defs[id.Name] = append(sc.defs[id.Name], x.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) == len(x.Values) {
				for i, id := range x.Names {
					sc.defs[id.Name] = append(sc.defs[id.Name], x.Values[i])
				}
			}
		}
		return true
	})
}

// values returns every string the expression can evaluate to, with dynamic
// parts shown as the dynamic marker.
func (sc *bindScanner) values(e ast.Expr, depth int) []string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if s, err := strconvUnquote(x.Value); err == nil {
				return []string{s}
			}
		}
	case *ast.ParenExpr:
		return sc.values(x.X, depth)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			var out []string
			for _, a := range sc.values(x.X, depth) {
				for _, b := range sc.values(x.Y, depth) {
					out = append(out, a+b)
				}
			}
			return out
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" {
				var out []string
				for _, format := range sc.values(x.Args[0], depth) {
					out = append(out, verbRE.ReplaceAllStringFunc(format, func(m string) string {
						if m == "%%" {
							return "%"
						}
						return dynamic
					}))
				}
				return out
			}
		}
	case *ast.Ident:
		if depth < 4 && len(sc.defs[x.Name]) > 0 {
			var out []string
			for _, d := range sc.defs[x.Name] {
				out = append(out, sc.values(d, depth+1)...)
			}
			return out
		}
	}
	return []string{dynamic}
}

// publicHostPort reports whether any value of the address expression has an
// all-interface host: an empty host (":port"), "0", "0.0.0.0", or an IPv6
// unspecified address. A host that is dynamic, or an address with no port, is
// not judged.
func (sc *bindScanner) publicHostPort(e ast.Expr) bool {
	for _, s := range sc.values(e, 0) {
		i := strings.LastIndex(s, ":")
		if i < 0 || strings.Contains(s[:i], dynamic) {
			continue
		}
		host := strings.Trim(s[:i], "[]")
		if host == "" || host == "0" {
			return true
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
			return true
		}
	}
	return false
}

// strconvUnquote unquotes a Go string literal token.
func strconvUnquote(lit string) (string, error) {
	return strconv.Unquote(lit)
}

// gatewayModuleRoot returns the KNIRVGATEWAY module root. Tests run in
// internal/config, so the root is two levels up.
func gatewayModuleRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func TestPortExceptionAllowListWellFormed(t *testing.T) {
	root := gatewayModuleRoot(t)
	names := map[string]bool{}
	for _, e := range PortExceptionAllowList {
		if names[e.Name] {
			t.Errorf("duplicate allow-list name %q", e.Name)
		}
		names[e.Name] = true
		switch e.Kind {
		case KindIngress, KindException, KindPending:
		default:
			t.Errorf("%s: unknown Kind %q", e.Name, e.Kind)
		}
		if e.Source == "" || e.Reason == "" || e.Decision == "" || e.Bind == "" || e.Proto == "" {
			t.Errorf("%s: Source, Reason, Decision, Bind and Proto must all be set", e.Name)
		}
		if _, err := os.Stat(filepath.Join(root, e.Source)); err != nil {
			t.Errorf("%s: Source %s does not exist: %v", e.Name, e.Source, err)
		}
	}
}

// TestDefaultPublicPortsAreAllowListed loads the default configuration (no env,
// no .env files) and checks that each public-listening port it selects is an
// allow-list entry with the same env var and default. A new default public port
// that is not in the table fails here.
func TestDefaultPublicPortsAreAllowListed(t *testing.T) {
	t.Chdir(t.TempDir())
	// Production mode requires SESSION_SECRET; port defaults do not depend on
	// the mode, so pin testnet to keep Load() free of secrets.
	t.Setenv("KNIRV_NETWORK_MODE", "testnet")
	t.Setenv("KNIRV_TESTNET", "")
	for _, e := range PortExceptionAllowList {
		if e.EnvVar != "" {
			t.Setenv(e.EnvVar, "")
		}
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() with default env: %v", err)
	}

	selected := map[string]int{
		"PORT":                              cfg.Port,
		"TURN_SERVER_UDP_PORT":              cfg.TurnServerUDPPort,
		"TURN_SERVER_TCP_PORT":              cfg.TurnServerTCPPort,
		"TUNNEL_REGISTRY_STUN_PORT":         cfg.TunnelRegistrySTUNPort,
		"TUNNEL_REGISTRY_CONTROL_PORT":      cfg.TunnelRegistryControlPort,
		"TUNNEL_REGISTRY_PUBLIC_RELAY_PORT": cfg.TunnelRegistryRelayPort,
		"DHT_PORT":                          cfg.DHTPort,
	}
	// Ports that are only public when their feature is enabled.
	if !cfg.TurnServerEnabled {
		delete(selected, "TURN_SERVER_UDP_PORT")
		delete(selected, "TURN_SERVER_TCP_PORT")
	}
	if !cfg.TunnelRegistryEnabled {
		delete(selected, "TUNNEL_REGISTRY_STUN_PORT")
		delete(selected, "TUNNEL_REGISTRY_CONTROL_PORT")
		delete(selected, "TUNNEL_REGISTRY_PUBLIC_RELAY_PORT")
	}

	byEnv := map[string]PortException{}
	for _, e := range PortExceptionAllowList {
		if e.EnvVar != "" {
			byEnv[e.EnvVar] = e
		}
	}
	for env, got := range selected {
		e, ok := byEnv[env]
		if !ok {
			t.Errorf("default config selects public port %s=%d but no allow-list entry names it", env, got)
			continue
		}
		if got != e.DefaultPort {
			t.Errorf("%s default is %d, allow-list %q says %d", env, got, e.Name, e.DefaultPort)
		}
	}
	// Reverse: every env-selected allow-list entry must be a default that the
	// config actually reads, so the table cannot rot silently.
	for env, e := range byEnv {
		if _, ok := selected[env]; !ok && env != "PORT" {
			if env == "TURN_SERVER_UDP_PORT" || env == "TURN_SERVER_TCP_PORT" ||
				env == "TUNNEL_REGISTRY_STUN_PORT" || env == "TUNNEL_REGISTRY_CONTROL_PORT" ||
				env == "TUNNEL_REGISTRY_PUBLIC_RELAY_PORT" {
				continue // feature-gated, checked above when enabled
			}
			t.Errorf("allow-list entry %q names %s, which the default config does not read", e.Name, env)
		}
	}
}

// TestNoUnlistedPublicBindInGatewaySource fails if any non-test gateway source
// file outside the allow-list contains a public-bind literal. Each allow-list
// Source must also still contain one, so stale entries are caught.
func TestNoUnlistedPublicBindInGatewaySource(t *testing.T) {
	root := gatewayModuleRoot(t)
	hits, err := scanPublicBinds(root, "internal", "cmd")
	if err != nil {
		t.Fatal(err)
	}
	// The table itself documents bind rules as strings; it is data, not a listener.
	delete(hits, "internal/config/exception_allowlist.go")
	allowed := map[string]bool{}
	for _, e := range PortExceptionAllowList {
		allowed[e.Source] = true
	}
	var unlisted []string
	for file, lines := range hits {
		if !allowed[file] {
			unlisted = append(unlisted, file+": "+lines[0])
		}
	}
	sort.Strings(unlisted)
	for _, u := range unlisted {
		t.Errorf("public bind literal outside the allow-list: %s", u)
	}
	for _, e := range PortExceptionAllowList {
		if len(hits[e.Source]) == 0 {
			t.Errorf("allow-list entry %q lists %s, which has no public bind literal any more; remove or fix the entry", e.Name, e.Source)
		}
	}
}

// TestPublicBindScannerSpellings proves the scanner judges each spelling of a
// bind, using synthetic one-function files in a temp dir (not the real source).
// Each body is one statement inside func f(p int, host, port, sockPath string).
// The last cases are the known blind spots: a host the scanner cannot see is
// not judged, so those must stay unflagged.
func TestPublicBindScannerSpellings(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		public bool
	}{
		{"Sprintf all-interface port", `_ = net.Listen("tcp", fmt.Sprintf(":%d", p))`, true},
		{"Sprintf string port", `_ = net.Listen("tcp", fmt.Sprintf(":%s", port))`, true},
		{"concatenated empty host", `_ = net.Listen("tcp", ":"+strconv.Itoa(p))`, true},
		{"zero host", `_ = net.Listen("tcp", "0:9999")`, true},
		{"0.0.0.0 literal", `_ = net.ListenPacket("udp4", "0.0.0.0:9999")`, true},
		{"0.0.0.0 via Sprintf", `_ = net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", p))`, true},
		{"IPv6 unspecified", `_ = net.Listen("tcp", "[::]:9999")`, true},
		{"empty host literal", `_ = net.Listen("tcp", ":9999")`, true},
		{"0.0.0.0 concatenated with port", `_ = net.Listen("tcp", "0.0.0.0:"+strconv.Itoa(p))`, true},
		{"IPv6 unspecified concatenated", `_ = net.Listen("tcp", "[::]:"+strconv.Itoa(p))`, true},
		{"zero host concatenated", `_ = net.Listen("tcp", "0:"+strconv.Itoa(p))`, true},
		{"resolve used for a bind", `_, _ = net.ResolveUDPAddr("udp", fmt.Sprintf(":%d", p))`, true},
		{"address held in a variable", "addr := fmt.Sprintf(\":%d\", p)\n\t_ = net.Listen(\"tcp\", addr)", true},
		{"http.Server Addr", `_ = &http.Server{Addr: ":9999"}`, true},
		{"http.Server Addr via variable", "a := \":\" + port\n\t_ = &http.Server{Addr: a}", true},
		{"libp2p all-interface multiaddr", `_ = libp2p.ListenAddrStrings("/ip4/0.0.0.0/tcp/9999")`, true},
		{"bare bind literal outside a call", `var _ = "0.0.0.0:9999"`, true},
		{"loopback literal", `_ = net.Listen("tcp", "127.0.0.1:8080")`, false},
		{"loopback concatenated", `_ = net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p))`, false},
		{"specific LAN IP", `_ = net.Listen("tcp", "192.168.1.20:8888")`, false},
		{"unix socket path", `_ = net.Listen("unix", sockPath)`, false},
		{"outbound dial to a named host", `_, _ = net.Dial("tcp", "stun.l.google.com:19302")`, false},
		{"KNOWN LIMIT: host read at run time", `_ = net.Listen("tcp", host+":"+port)`, false},
		{"KNOWN LIMIT: address parameter", `_ = net.Listen("tcp", sockPath+":"+port)`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			dir := filepath.Join(tmp, "internal", "rogue")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			src := "package rogue\n\nfunc f(p int, host, port, sockPath string) {\n\t" + c.body + "\n}\n"
			if err := os.WriteFile(filepath.Join(dir, "rogue.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			hits, err := scanPublicBinds(tmp, "internal")
			if err != nil {
				t.Fatal(err)
			}
			got := len(hits["internal/rogue/rogue.go"]) > 0
			if got != c.public {
				t.Fatalf("body %q: public=%v, scanner says %v (hits %v)", c.body, c.public, got, hits)
			}
		})
	}
}
