// Package boundary holds tests that guard the repository's structure:
// the dependency direction between packages (AGENTS.md, "Dependency
// direction"), the module's dependencies (spec §11) and function length
// (AGENTS.md, "Changing code").
package boundary

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/d0u9/bark-gate"

// allowed lists, for each package, the internal packages it may import.
// Keep in sync with AGENTS.md; change both only with the maintainer's approval.
var allowed = map[string][]string{
	"cmd/bark-gate":      nil, // anything
	"internal/boundary":  {},
	"internal/push":      {},
	"internal/ratelimit": {},
	"internal/access":    {"push"},
	"internal/watchdog":  {"push"},
	"internal/upstream":  {"push"},
	"internal/server":    {"access", "push", "ratelimit", "watchdog"},
	"internal/config":    {"access", "push", "ratelimit", "watchdog"},
	"internal/barktest":  {"push"},
}

// testOnly may be imported by _test.go files of any package, and by nothing
// else.
const testOnly = module + "/internal/barktest"

// domain packages are plain logic: no HTTP.
var domain = []string{"internal/push", "internal/ratelimit", "internal/access", "internal/watchdog"}

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// imports returns every package directory with Go files, mapped to the
// import paths its files use (tests included).
func imports(t *testing.T) map[string][]string {
	t.Helper()
	root := repoRoot(t)
	out := map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, filepath.Dir(path))
		rel = filepath.ToSlash(rel)
		if _, ok := out[rel]; !ok {
			out[rel] = []string{}
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if p == testOnly {
				if !strings.HasSuffix(path, "_test.go") {
					t.Errorf("%s: only test files may import %s", rel, p)
				}
				continue
			}
			out[rel] = append(out[rel], p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDependencyDirection(t *testing.T) {
	for pkg, imps := range imports(t) {
		allow, known := allowed[pkg]
		if !known {
			t.Errorf("%s: package not in the dependency table; ask the maintainer before adding a package", pkg)
			continue
		}
		for _, imp := range imps {
			if slices.Contains(domain, pkg) && (imp == "net/http" || strings.HasPrefix(imp, "net/http/")) {
				t.Errorf("%s: domain package imports %s", pkg, imp)
			}
			name, internal := strings.CutPrefix(imp, module+"/internal/")
			if !internal || allow == nil {
				continue
			}
			if !slices.Contains(allow, strings.TrimSuffix(name, "_test")) {
				t.Errorf("%s: may not import internal/%s", pkg, name)
			}
		}
	}
}

func TestModuleDependencies(t *testing.T) {
	cmd := exec.Command("go", "mod", "edit", "-json")
	cmd.Dir = repoRoot(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var mod struct{ Require []struct{ Path string } }
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatal(err)
	}
	for _, r := range mod.Require {
		if r.Path != "gopkg.in/yaml.v3" {
			t.Errorf("go.mod requires %s; only gopkg.in/yaml.v3 is allowed (spec §11)", r.Path)
		}
	}
}
