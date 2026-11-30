package launcher

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"os"
	"strings"
	"testing"
)

// listenValueIsPublic reports whether a child argument or env value names an
// all-interface listener: an empty host (":port"), "0", "0.0.0.0" or an IPv6
// unspecified address, optionally behind a URL scheme. A value with no port is
// not a listener and is not judged. It mirrors the gateway bind guard
// (KNIRVGATEWAY internal/config/exception_allowlist_test.go) for child spawns.
func listenValueIsPublic(v string) bool {
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	i := strings.LastIndex(v, ":")
	if i < 0 {
		return false
	}
	host := strings.Trim(v[:i], "[]")
	if host == "" || host == "0" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// launcherOwnedChildValues returns the argument and env values the launcher
// itself builds for the children it starts, from pure builders only. Nothing is
// spawned. Entries that inherit the launcher's environment (xiond, ipfs,
// backend) are not included, because the host environment is not under test;
// their launcher-owned keys are checked separately.
func launcherOwnedChildValues(t *testing.T) []string {
	t.Helper()
	var vals []string
	vals = append(vals, backendCommandArgs("/synthetic/backend.yaml", true, true, true, true, true, "/synthetic/run/llama.sock")...)
	vals = append(vals, uloraServiceEnv("/synthetic/app", "synthetic-token")...)
	vals = append(vals, llamaHarnessEnv(LlamaConfig{
		Enabled: true, ModelURL: "https://models.example/synthetic.gguf", ModelName: "synthetic",
		ModelPath: "/synthetic/model.gguf", Parallel: 2, CtxSize: 4096, Threads: 4,
	})...)
	vals = append(vals, agentControlSocketEnv("/synthetic/app"))
	for _, kv := range ipfsChildEnv("/synthetic/ipfs") {
		if strings.HasPrefix(kv, "IPFS_PATH=") {
			vals = append(vals, kv)
		}
	}
	return vals
}

// TestLauncherChildArgsAndEnvBindLoopbackOrSocket checks that every listen
// address the launcher hands a child is loopback or a Unix socket.
func TestLauncherChildArgsAndEnvBindLoopbackOrSocket(t *testing.T) {
	for _, v := range launcherOwnedChildValues(t) {
		value := v
		if i := strings.Index(v, "="); i >= 0 && !strings.Contains(v[:i], "/") {
			value = v[i+1:]
		}
		if listenValueIsPublic(value) {
			t.Errorf("launcher child value %q names an all-interface listener", v)
		}
	}

	// The sockets the children are told to use must be Unix socket paths.
	env := strings.Join(uloraServiceEnv("/synthetic/app", "t"), "\n")
	for _, want := range []string{"ULORA_SOCKET_PATH=/synthetic/app/sockets/ulora.sock"} {
		if !strings.Contains(env, want) {
			t.Errorf("ulora env lost its socket path: want %q in %q", want, env)
		}
	}
	if got := agentControlSocketEnv("/synthetic/app"); !strings.HasSuffix(got, ".sock") {
		t.Errorf("agent control is not a socket path: %q", got)
	}
}

// TestListenValueIsPublicSpellings pins the value rule on synthetic inputs, so
// the child check above cannot pass just because the rule is too weak.
func TestListenValueIsPublicSpellings(t *testing.T) {
	public := []string{":3003", "0.0.0.0:3004", "[::]:3005", "0:3478", "http://0.0.0.0:9000", ":0"}
	private := []string{"127.0.0.1:26657", "tcp://127.0.0.1:1317", "[::1]:9091", "/run/x/ulora.sock", "10.0.0.5:8888", "no-port-here"}
	for _, v := range public {
		if !listenValueIsPublic(v) {
			t.Errorf("%q should be public", v)
		}
	}
	for _, v := range private {
		if listenValueIsPublic(v) {
			t.Errorf("%q should not be public", v)
		}
	}
}

// TestXionChildListenFlagsStayLoopback reads the inline xiond start arguments.
// They are built in place in startXion, so they are checked against the source.
// The CometBFT P2P listener is not passed a laddr; it keeps its default
// 0.0.0.0:26656 and is the accepted Xion exception (PORT_EXCEPTIONS.md section B).
func TestXionChildListenFlagsStayLoopback(t *testing.T) {
	src, err := os.ReadFile("launcher.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"--rpc.laddr", "tcp://127.0.0.1:26657"`,
		`"--grpc.address", "127.0.0.1:9091"`,
		`"--api.address", "tcp://127.0.0.1:1317"`,
	} {
		if !strings.Contains(string(src), want) {
			t.Errorf("xiond start no longer passes loopback listener %s", want)
		}
	}
	if strings.Contains(string(src), `"--p2p.laddr"`) {
		t.Errorf("xiond now sets --p2p.laddr; re-check PORT_EXCEPTIONS.md section B")
	}
}

// TestLauncherAllInterfaceListensArePinned lists every net.Listen call in the
// launcher's non-test sources whose address is all-interface, and every string
// literal that names 0.0.0.0. Each must be in the pinned set. Adding a new
// all-interface listener or literal fails here until it is reviewed and pinned.
func TestLauncherAllInterfaceListensArePinned(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	listens := map[string]bool{}
	literals := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) >= 2 {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "net" && strings.HasPrefix(sel.Sel.Name, "Listen") {
							if addr := listenAddrText(x.Args[1]); addr != "" && listenValueIsPublic(addr) {
								listens[name+": "+fn.Name.Name] = true
							}
						}
					}
				case *ast.BasicLit:
					if x.Kind == token.STRING && strings.Contains(x.Value, "0.0.0.0") {
						literals[name+": "+x.Value] = true
					}
				}
				return true
			})
		}
	}
	wantListens := map[string]bool{
		// Port probe: binds :port only to learn whether it is free, then closes it. It serves nothing.
		"launcher.go: waitForPortFreeMain": true,
	}
	wantLiterals := map[string]bool{
		// The KNIRVSERVER wrapper's own front door (:8090), not a child service.
		`launcher.go: "0.0.0.0"`: true,
	}
	for k := range listens {
		if !wantListens[k] {
			t.Errorf("unpinned all-interface listener in launcher: %s", k)
		}
	}
	for k := range wantListens {
		if !listens[k] {
			t.Errorf("pinned listener %s no longer found; update the pin", k)
		}
	}
	for k := range literals {
		if !wantLiterals[k] {
			t.Errorf("unpinned 0.0.0.0 literal in launcher: %s", k)
		}
	}
	for k := range wantLiterals {
		if !literals[k] {
			t.Errorf("pinned literal %s no longer found; update the pin", k)
		}
	}
}

// listenAddrText returns the literal text of a listen address argument: a
// string literal, or the format of fmt.Sprintf with its verbs replaced by a
// placeholder of "0" (so ":%d" reads as ":0"). Other forms return "".
func listenAddrText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return strings.Trim(x.Value, "\"`")
		}
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sprintf" && len(x.Args) > 0 {
			if lit, ok := x.Args[0].(*ast.BasicLit); ok {
				s := strings.Trim(lit.Value, "\"`")
				s = strings.ReplaceAll(s, "%d", "0")
				return strings.ReplaceAll(s, "%s", "0")
			}
		}
	}
	return ""
}
