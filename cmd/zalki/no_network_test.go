package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Zalki core makes no network connection. Its clients, plugins and tools talk
// over local Unix sockets, files and standard streams. This test reads the
// production source and fails on a network import or on a dial or listen call
// that is not for a Unix socket. It is a guard on the source, not a proof: a
// new network path has to be added to the allowed list below on purpose.

// networkAllowed lists the files that may use the HTTP and WebSocket packages.
// Codex talks to its app server over a Unix socket with the WebSocket protocol.
var networkAllowed = map[string]bool{"internal/adapters/codex/codex_app_server.go": true}

var networkImports = []string{
	"net/http", "net/smtp", "net/rpc", "net/textproto", "net/http/httputil", "crypto/tls",
	"github.com/coder/websocket", "github.com/coder/websocket/wsjson",
	"golang.org/x/net", "google.golang.org/grpc",
}

var (
	unixNetworks     = []string{"unix", "unixgram", "unixpacket"}
	internetNetworks = []string{"tcp", "tcp4", "tcp6", "udp", "udp4", "udp6", "ip", "ip4", "ip6"}
)

// dialNames always need a Unix network. listenNames are checked only when they
// are called with a network name that is not a Unix one (core has its own method
// called Listen).
var (
	dialNames   = []string{"DialContext", "DialTimeout", "Dial"}
	listenNames = []string{"Listen", "ListenPacket"}
)

func TestZalkiCoreMakesNoNetworkConnections(t *testing.T) {
	root := filepath.Join("..", "..")
	sources := productionSources(t, root)
	if len(sources) < 100 {
		t.Fatalf("read %d source files: the inventory is too small", len(sources))
	}
	for _, path := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, problem := range append(networkUse(file, networkAllowed[rel]), processUse(file)...) {
			t.Errorf("%s: %s", rel, problem)
		}
	}
}

// productionSources lists the Go files of cmd and internal that are not tests.
func productionSources(t *testing.T, root string) []string {
	t.Helper()
	var sources []string
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case entry.IsDir() && entry.Name() == "testdata":
				return filepath.SkipDir
			case !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
				sources = append(sources, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return sources
}

func TestTheNetworkGuardFindsNetworkUse(t *testing.T) {
	for name, test := range map[string]struct {
		source  string
		allowed bool
		want    int
	}{
		"http import":      {"package p\nimport \"net/http\"\nvar _ = http.Get", false, 1},
		"http allowed":     {"package p\nimport \"net/http\"\nvar _ = http.Get", true, 0},
		"tls import":       {"package p\nimport \"crypto/tls\"\nvar _ tls.Config", false, 1},
		"net dial":         {"package p\nimport \"net\"\nfunc f() { net.Dial(\"unix\", \"x\") }", false, 1},
		"net lookup":       {"package p\nimport \"net\"\nfunc f() { net.LookupHost(\"x\") }", false, 1},
		"net listen":       {"package p\nimport \"net\"\nfunc f() { net.Listen(\"tcp\", \":0\") }", false, 1},
		"dialer tcp":       {"package p\nimport \"net\"\nfunc f(d net.Dialer) { d.DialContext(nil, \"tcp\", \"x\") }", false, 1},
		"dialer variable":  {"package p\nimport \"net\"\nfunc f(d net.Dialer, n string) { d.DialContext(nil, n, \"x\") }", false, 1},
		"dialer unix":      {"package p\nimport \"net\"\nfunc f(d net.Dialer) { d.DialContext(nil, \"unix\", \"x\") }", false, 0},
		"listener tcp":     {"package p\nfunc f(l interface{ Listen(any, string, string) }) { l.Listen(nil, \"tcp\", \"x\") }", false, 1},
		"own listen":       {"package p\nfunc f(l interface{ Listen(any, int) }) { l.Listen(nil, 3) }", false, 0},
		"unix listen":      {"package p\nimport \"net\"\nfunc f() { net.ListenUnix(\"unix\", nil) }", false, 0},
		"websocket remote": {"package p\nimport \"github.com/coder/websocket\"\nfunc f() { websocket.Dial(nil, \"wss://example.com/\", nil) }", true, 1},
		"websocket local":  {"package p\nimport \"github.com/coder/websocket\"\nfunc f() { websocket.Dial(nil, \"ws://localhost/\", nil) }", true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", test.source, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := networkUse(file, test.allowed); len(got) != test.want {
				t.Fatalf("found %v, want %d problems", got, test.want)
			}
		})
	}
}

// networkUse returns the network imports and network calls of one source file.
func networkUse(file *ast.File, allowed bool) []string {
	var problems []string
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		if !allowed && slices.ContainsFunc(networkImports, func(banned string) bool { return path == banned || strings.HasPrefix(path, banned+"/") }) {
			problems = append(problems, "imports "+path)
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if problem := networkCall(call); problem != "" {
				problems = append(problems, problem)
			}
		}
		return true
	})
	return problems
}

func networkCall(call *ast.CallExpr) string {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	name := selector.Sel.Name
	if receiver, ok := selector.X.(*ast.Ident); ok && (receiver.Name == "net" || receiver.Name == "websocket") {
		return packageCall(receiver.Name, name, call)
	}
	switch {
	case slices.Contains(dialNames, name):
		if !hasUnixNetwork(call) {
			return "calls " + name + " without a Unix network"
		}
	case slices.Contains(listenNames, name):
		for _, arg := range call.Args {
			if literal := stringLiteral(arg); slices.Contains(internetNetworks, literal) {
				return "calls " + name + " with the network " + literal
			}
		}
	}
	return ""
}

// packageCall checks a call of a function of the net or websocket package.
func packageCall(pkg, name string, call *ast.CallExpr) string {
	switch pkg {
	case "net":
		dial, listen := strings.HasPrefix(name, "Dial"), strings.HasPrefix(name, "Listen") && name != "ListenUnix"
		if dial || listen || strings.HasPrefix(name, "Lookup") || strings.HasPrefix(name, "Resolve") {
			return "calls net." + name
		}
	case "websocket":
		if name == "Dial" && (len(call.Args) < 2 || stringLiteral(call.Args[1]) != "ws://localhost/") {
			return "websocket.Dial with an address other than ws://localhost/"
		}
	}
	return ""
}

func hasUnixNetwork(call *ast.CallExpr) bool {
	for _, arg := range call.Args[:min(len(call.Args), 2)] {
		if slices.Contains(unixNetworks, stringLiteral(arg)) {
			return true
		}
	}
	return false
}

func stringLiteral(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	value, _ := strconv.Unquote(literal.Value)
	return value
}
