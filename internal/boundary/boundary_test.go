// Package boundary holds tests that guard the repository's structure:
// the dependency direction between packages (docs/development.md, "Dependency
// direction"), the module's dependencies (spec §11) and function length
// (docs/development.md, "Changing code"), direct side effects and diagnostics, copied
// code, data paths in source, language, and the rule files themselves.
package boundary

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/d0u9/bark-gate"

// allowed lists, for each package, the internal packages it may import.
// Keep in sync with docs/development.md; change both only with the maintainer's approval.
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
	out := map[string][]string{}
	for _, f := range goFiles(t) {
		if _, ok := out[f.pkg]; !ok {
			out[f.pkg] = []string{}
		}
		for _, imp := range f.ast.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if p == testOnly {
				if !f.test {
					t.Errorf("%s: only test files may import %s", f.path, p)
				}
				continue
			}
			out[f.pkg] = append(out[f.pkg], p)
		}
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
		if r.Path != "go.yaml.in/yaml/v3" {
			t.Errorf("go.mod requires %s; only go.yaml.in/yaml/v3 is allowed (spec §11)", r.Path)
		}
	}
}
