package bus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A folder that the sources join to the state folder must be in stateFolders, or
// the doctor does not check it.
func TestStateFoldersHasEveryFolderTheSourcesUse(t *testing.T) {
	found := map[string]string{}
	for _, root := range []string{".", "../pluginfeed", "../config", "../../cmd/zalki"} {
		for _, name := range sourceStateFolders(t, root) {
			found[name] = root
		}
	}
	for name, root := range found {
		if !slices.Contains(stateFolders, name) {
			t.Errorf("%s uses the state folder %q, which stateFolders lacks", root, name)
		}
	}
	if len(found) < 8 {
		t.Fatalf("the source scan found only %v", found)
	}
	for _, name := range []string{"admission", "admission/grok-v1", "transactions/grok-admission-v1"} {
		if _, ok := found[name]; !ok {
			t.Errorf("the scan missed loop-built state folder %q", name)
		}
	}
	for i, name := range stateFolders {
		if parent := path.Dir(name); parent != "." && !slices.Contains(stateFolders[:i], parent) {
			t.Errorf("stateFolders must list %q before %q", parent, name)
		}
	}
}

func sourceStateFolders(t *testing.T, root string) []string {
	t.Helper()
	constants, calls, bodies := stateJoins(t, root)
	var folders []string
	for _, call := range calls {
		name, ok := folderName(call.Args[1], constants)
		if ok && name != "lock" && !strings.ContainsAny(name, ".*") {
			folders = append(folders, name)
		}
	}
	for _, body := range bodies {
		folders = append(folders, loopStateFolders(body, constants)...)
	}
	return folders
}

// stateJoins returns string constants, direct state joins and function bodies
// that may build state paths with loops.
func stateJoins(t *testing.T, root string) (map[string]string, []*ast.CallExpr, []*ast.BlockStmt) {
	t.Helper()
	constants := map[string]string{}
	var calls []*ast.CallExpr
	var bodies []*ast.BlockStmt
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			noteStateJoin(node, constants, &calls)
			if fn, ok := node.(*ast.FuncDecl); ok && fn.Body != nil {
				bodies = append(bodies, fn.Body)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return constants, calls, bodies
}

// loopStateFolders follows a directory initialized from the state root and
// extended by each segment of a literal range. The extension can be a
// filepath.Join or a helper that checks and returns the next directory.
func loopStateFolders(body *ast.BlockStmt, constants map[string]string) []string {
	roots := checkedStateRoots(body)
	cursors := map[string]bool{}
	var folders []string
	for _, statement := range body.List {
		switch stmt := statement.(type) {
		case *ast.AssignStmt:
			if len(stmt.Lhs) == 1 && len(stmt.Rhs) == 1 {
				source := types.ExprString(stmt.Rhs[0])
				cursors[types.ExprString(stmt.Lhs[0])] = roots[source] || isStateExpr(source)
			}
		case *ast.RangeStmt:
			if literal, ok := stmt.X.(*ast.CompositeLit); ok && stmt.Value != nil &&
				advancesStateCursor(stmt.Body, cursors, types.ExprString(stmt.Value)) {
				folders = append(folders, folderPrefixes(literal.Elts, constants)...)
			}
		}
	}
	return folders
}

func checkedStateRoots(body *ast.BlockStmt) map[string]bool {
	roots := map[string]bool{}
	ast.Inspect(body, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 1 &&
			types.ExprString(call.Fun) == "fsutil.CheckPrivateStateDir" {
			roots[types.ExprString(call.Args[0])] = true
		}
		return true
	})
	return roots
}

func advancesStateCursor(body *ast.BlockStmt, cursors map[string]bool, part string) bool {
	next := map[string]string{}
	for _, statement := range body.List {
		assign, ok := statement.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) != 1 {
			continue
		}
		target := types.ExprString(assign.Lhs[0])
		if cursors[target] && next[types.ExprString(assign.Rhs[0])] == target {
			return true
		}
		source := stateCursorInput(assign.Rhs[0], cursors, part)
		if source != "" {
			if source == target {
				return true
			}
			next[target] = source
		}
	}
	return false
}

func stateCursorInput(expr ast.Expr, cursors map[string]bool, part string) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) < 2 || types.ExprString(call.Args[1]) != part {
		return ""
	}
	parent := types.ExprString(call.Args[0])
	if cursors[parent] {
		return parent
	}
	return ""
}

func folderPrefixes(parts []ast.Expr, constants map[string]string) []string {
	var folders []string
	var prefix string
	for _, part := range parts {
		name, ok := folderName(part, constants)
		if !ok || name == "" || strings.ContainsAny(name, ".*") {
			break
		}
		prefix = path.Join(prefix, name)
		folders = append(folders, prefix)
	}
	return folders
}

// noteStateJoin records a string constant, or a Join on the state folder.
func noteStateJoin(node ast.Node, constants map[string]string, calls *[]*ast.CallExpr) {
	switch n := node.(type) {
	case *ast.ValueSpec:
		for i, value := range n.Values {
			if text, ok := folderName(value, nil); ok && i < len(n.Names) {
				constants[n.Names[i].Name] = text
			}
		}
	case *ast.CallExpr:
		if types.ExprString(n.Fun) == "filepath.Join" && len(n.Args) > 1 && isStateExpr(types.ExprString(n.Args[0])) {
			*calls = append(*calls, n)
		}
	}
}

func isStateExpr(expr string) bool {
	return expr == "state" || expr == "stateDir.Value" || strings.HasSuffix(expr, ".dir") ||
		strings.HasSuffix(expr, ".state") || strings.HasSuffix(expr, ".Dir()")
}

func folderName(expr ast.Expr, constants map[string]string) (string, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		text, err := strconv.Unquote(v.Value)
		return text, err == nil && v.Kind == token.STRING
	case *ast.Ident:
		text, ok := constants[v.Name]
		return text, ok
	}
	return "", false
}
