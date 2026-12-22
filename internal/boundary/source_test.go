package boundary

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// goFile is one parsed Go file of the repository.
type goFile struct {
	path, pkg string // slash-separated, relative to the repository root
	test      bool   // a _test.go file
	fset      *token.FileSet
	ast       *ast.File
}

func (f goFile) line(p token.Pos) int { return f.fset.Position(p).Line }

// files returns the repository's files with one of the extensions, relative
// to the root. Hidden directories and testdata are skipped.
func files(t *testing.T, extensions ...string) []string {
	t.Helper()
	root := repoRoot(t)
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if !d.IsDir() && slices.Contains(extensions, filepath.Ext(path)) {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), path))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func goFiles(t *testing.T) []goFile {
	t.Helper()
	fset := token.NewFileSet()
	var out []goFile
	for _, path := range files(t, ".go") {
		f, err := parser.ParseFile(fset, path, read(t, path), parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, goFile{path: path, pkg: filepath.ToSlash(filepath.Dir(path)),
			test: strings.HasSuffix(path, "_test.go"), fset: fset, ast: f})
	}
	return out
}

const (
	entryPoint = "cmd/bark-gate/main.go"
	stateFile  = "internal/watchdog/state.go"
)

// effects maps each guarded use of a package to the only file that may
// contain it, or to "" for none. Adding a file needs a new owner in
// docs/development.md first.
var effects = []struct {
	pkg, names, owner string // names is a regular expression
}{
	{"os", "Create|CreateTemp|OpenFile|WriteFile|Rename|Remove|RemoveAll|Mkdir|MkdirAll|MkdirTemp|Chmod|Chown|Link|Symlink|Truncate|CopyFS|OpenRoot", stateFile},
	{"os", "StartProcess", ""},
	{"os/exec", ".*", ""},
	{"os", "Stdout|Stderr", entryPoint},
	{"fmt", "Print|Printf|Println|Fprint|Fprintf|Fprintln", entryPoint},
	{"log", ".*", ""},
	{"log/slog", "NewJSONHandler|NewTextHandler", entryPoint},
	{"log/slog", "SetDefault|Default|Debug|Info|Warn|Error|Log|LogAttrs|(Debug|Info|Warn|Error)Context", ""},
	{"embed", ".*", ""},
}

// TestSideEffects checks that files, processes, diagnostics and the log
// backend are touched only by their owners. Test doubles are exempt.
func TestSideEffects(t *testing.T) {
	for _, f := range goFiles(t) {
		if f.test || f.pkg == "internal/barktest" {
			continue
		}
		imported := map[string]string{} // local name to import path
		for _, imp := range f.ast.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			name := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			imported[name] = path
			if name == "." || path == "embed" || path == "log" || path == "os/exec" {
				t.Errorf("%s: may not import %s as %s", f.path, path, name)
			}
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "print" || id.Name == "println") {
					t.Errorf("%s:%d: builtin %s", f.path, f.line(n.Pos()), id.Name)
				}
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			for _, e := range effects {
				if imported[id.Name] == e.pkg && f.path != e.owner && regexp.MustCompile("^("+e.names+")$").MatchString(sel.Sel.Name) {
					t.Errorf("%s:%d: %s.%s belongs to %q", f.path, f.line(n.Pos()), id.Name, sel.Sel.Name, e.owner)
				}
			}
			return true
		})
	}
}

var hostPath = regexp.MustCompile("^[\"`]/(Users|bin|data|etc|home|opt|private|root|run|srv|tmp|usr|var)(/|[\"`]$)")

// TestNoHostPaths checks that no source file holds a path on the host: every
// path comes from the configuration.
func TestNoHostPaths(t *testing.T) {
	for _, f := range goFiles(t) {
		if f.test {
			continue
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && hostPath.MatchString(lit.Value) {
				t.Errorf("%s:%d: host path %s", f.path, f.line(n.Pos()), lit.Value)
			}
			return true
		})
	}
}

// TestNoCopies checks that no function body and no struct shape appears in
// two packages. One-line bodies and one-field structs are too small to count.
func TestNoCopies(t *testing.T) {
	seen := map[string]goFile{}
	for _, f := range goFiles(t) {
		if f.test {
			continue
		}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			var part ast.Node
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Body != nil && len(n.Body.List) > 1 {
					part = n.Body
				}
			case *ast.StructType:
				if n.Fields.NumFields() > 1 {
					for _, field := range n.Fields.List {
						field.Doc, field.Comment = nil, nil // a comment does not make it another shape
					}
					part = n
				}
			}
			if part == nil {
				return true
			}
			var text bytes.Buffer
			if err := printer.Fprint(&text, f.fset, part); err != nil {
				t.Fatal(err)
			}
			key := strings.Join(strings.Fields(text.String()), " ")
			if other, dup := seen[key]; dup && other.pkg != f.pkg {
				t.Errorf("%s:%d: copy of code in %s", f.path, f.line(part.Pos()), other.path)
			}
			seen[key] = f
			return true
		})
	}
}

func foreign(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) })
}

// TestEnglish checks that text is in a Latin script, except string literals
// in tests, whose point may be non-ASCII input.
func TestEnglish(t *testing.T) {
	for _, path := range files(t, ".md", ".yaml", ".yml") {
		if foreign(read(t, path)) {
			t.Errorf("%s: text in another script", path)
		}
	}
	for _, f := range goFiles(t) {
		text := read(t, f.path)
		if f.test {
			ast.Inspect(f.ast, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					text = strings.ReplaceAll(text, lit.Value, "")
				}
				return true
			})
		}
		if foreign(text) {
			t.Errorf("%s: text in another script", f.path)
		}
	}
}
