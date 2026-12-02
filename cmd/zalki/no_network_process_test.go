package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// Two more ways to reach the network that the import and dial rules do not see:
// starting a program whose job is to talk to the network, and opening a socket
// of the IP families by a system call. The rules read the same production source
// as no_network_test.go and have the same limit: a program name that is not a
// string constant of its file cannot be read.

// networkPrograms are the programs that no Zalki code may start.
var networkPrograms = []string{"curl", "wget", "nc", "ncat", "netcat", "socat", "telnet", "ssh", "scp", "sftp", "ftp", "nmap", "ping", "dig", "nslookup"}

var shellPrograms = []string{"sh", "bash", "zsh", "dash"}

// processUse returns the network programs and IP sockets that one source file starts or opens.
func processUse(file *ast.File) []string {
	constants := stringConstants(file)
	var problems []string
	ast.Inspect(file, func(node ast.Node) bool {
		switch typed := node.(type) {
		case *ast.CallExpr:
			if problem := startedProgram(typed, constants); problem != "" {
				problems = append(problems, problem)
			} else if problem := openedSocket(typed); problem != "" {
				problems = append(problems, problem)
			}
		case *ast.SelectorExpr:
			if typed.Sel.Name == "SockaddrInet4" || typed.Sel.Name == "SockaddrInet6" {
				problems = append(problems, "uses "+typed.Sel.Name)
			}
		}
		return true
	})
	return problems
}

// stringConstants maps the package-level names of a file that are string literals.
func stringConstants(file *ast.File) map[string]string {
	constants := map[string]string{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != len(value.Values) {
				continue
			}
			for i, name := range value.Names {
				if literal := stringLiteral(value.Values[i]); literal != "" {
					constants[name.Name] = literal
				}
			}
		}
	}
	return constants
}

// startedProgram checks exec.Command and exec.CommandContext. The program may be
// a literal, or a string constant of the same file. A shell is also refused when
// one of its arguments names a network program.
func startedProgram(call *ast.CallExpr, constants map[string]string) string {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Command" && selector.Sel.Name != "CommandContext" {
		return ""
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "exec" {
		return ""
	}
	args := call.Args
	if selector.Sel.Name == "CommandContext" && len(args) > 0 {
		args = args[1:]
	}
	if len(args) == 0 {
		return ""
	}
	program := programName(args[0], constants)
	if slices.Contains(networkPrograms, program) {
		return "starts " + program
	}
	if slices.Contains(shellPrograms, program) {
		if word := networkWordIn(args[1:], constants); word != "" {
			return "starts " + program + " with " + word
		}
	}
	return ""
}

// networkWordIn returns the first network program that a shell command line
// names. The line is split into words, and each word is read by its base name,
// so "curl https://example.com" and "/usr/bin/wget -q http://example.com/x" are both found.
func networkWordIn(args []ast.Expr, constants map[string]string) string {
	for _, arg := range args {
		line := stringLiteral(arg)
		if ident, ok := arg.(*ast.Ident); ok && line == "" {
			line = constants[ident.Name]
		}
		for _, word := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t\n;|&()`$'\"<>", r) }) {
			if base := word[strings.LastIndex(word, "/")+1:]; slices.Contains(networkPrograms, base) {
				return base
			}
		}
	}
	return ""
}

// programName is the base name of a literal or constant program, or "".
func programName(expr ast.Expr, constants map[string]string) string {
	value := stringLiteral(expr)
	if ident, ok := expr.(*ast.Ident); ok && value == "" {
		value = constants[ident.Name]
	}
	if slash := strings.LastIndex(value, "/"); slash >= 0 {
		value = value[slash+1:]
	}
	return value
}

// openedSocket checks syscall.Socket and unix.Socket: the first argument must be
// the Unix family, spelled out.
func openedSocket(call *ast.CallExpr) string {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Socket" {
		return ""
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "syscall" && pkg.Name != "unix" {
		return ""
	}
	if len(call.Args) > 0 {
		if family, ok := call.Args[0].(*ast.SelectorExpr); ok && (family.Sel.Name == "AF_UNIX" || family.Sel.Name == "AF_LOCAL") {
			return ""
		}
	}
	return "opens a socket that is not AF_UNIX"
}

func TestTheProcessAndSocketGuardFindsNetworkUse(t *testing.T) {
	for name, test := range map[string]struct {
		source string
		want   int
	}{
		"curl":               {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"curl\", \"x\") }", 1},
		"wget with a path":   {"package p\nimport \"os/exec\"\nfunc f(c any) { exec.CommandContext(c, \"/usr/bin/wget\", \"x\") }", 1},
		"nc by a constant":   {"package p\nimport \"os/exec\"\nconst tool = \"nc\"\nfunc f(c any) { exec.CommandContext(c, tool, \"x\") }", 1},
		"shell with curl":    {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"sh\", \"-c\", \"echo a; curl x\") }", 1},
		"shell with a URL":   {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"sh\", \"-c\", \"curl https://example.com\") }", 1},
		"shell wget flags":   {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"bash\", \"-c\", \"wget -q -O- http://example.com/x\") }", 1},
		"shell path in line": {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"sh\", \"-c\", \"cd /tmp && /usr/bin/curl http://a/b\") }", 1},
		"shell quoted":       {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"sh\", \"-c\", \"x=$(curl http://a/b)\") }", 1},
		"shell line const":   {"package p\nimport \"os/exec\"\nconst line = \"echo a | nc 1.2.3.4 80\"\nfunc f() { exec.Command(\"zsh\", \"-c\", line) }", 1},
		"shell with echo":    {"package p\nimport \"os/exec\"\nfunc f() { exec.Command(\"sh\", \"-c\", \"echo a\") }", 0},
		"fixed program":      {"package p\nimport \"os/exec\"\nfunc f(c any) { exec.CommandContext(c, \"codex\", \"x\") }", 0},
		"variable program":   {"package p\nimport \"os/exec\"\nfunc f(p string) { exec.Command(p) }", 0},
		"inet socket":        {"package p\nimport \"syscall\"\nfunc f() { syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0) }", 1},
		"inet6 socket":       {"package p\nimport \"golang.org/x/sys/unix\"\nfunc f() { unix.Socket(unix.AF_INET6, unix.SOCK_DGRAM, 0) }", 1},
		"unknown family":     {"package p\nimport \"syscall\"\nfunc f(n int) { syscall.Socket(n, 1, 0) }", 1},
		"unix socket":        {"package p\nimport \"syscall\"\nfunc f() { syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0) }", 0},
		"inet address":       {"package p\nimport \"golang.org/x/sys/unix\"\nvar _ = &unix.SockaddrInet4{}", 1},
		"another Socket fn":  {"package p\nfunc f(s interface{ Socket() }) { s.Socket() }", 0},
	} {
		t.Run(name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", test.source, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := processUse(file); len(got) != test.want {
				t.Fatalf("found %v, want %d problems", got, test.want)
			}
		})
	}
}
