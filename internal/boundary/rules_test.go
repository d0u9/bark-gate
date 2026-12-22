package boundary

import (
	"go/ast"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// rulesFile holds the project rules that AGENTS.md points to.
const rulesFile = "docs/development.md"

// maxAgentsFile is how much of AGENTS.md Codex reads by default; rules past it
// would be cut off silently.
const maxAgentsFile = 32 << 10

func TestAgentsFileSize(t *testing.T) {
	if n := len(read(t, "AGENTS.md")); n > maxAgentsFile {
		t.Errorf("AGENTS.md is %d bytes, limit %d; move project rules to %s", n, maxAgentsFile, rulesFile)
	}
}

var quoted = regexp.MustCompile("`([^`]+)`")

// names returns the backquoted names in s.
func names(s string) []string {
	out := []string{}
	for _, m := range quoted.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return out
}

// table returns the rows of the docs/development.md table with the given header.
func table(t *testing.T, header string) [][]string {
	t.Helper()
	_, rest, found := strings.Cut(read(t, rulesFile), header+"\n")
	if !found {
		t.Fatalf("docs/development.md has no table %q", header)
	}
	var rows [][]string
	for _, line := range strings.Split(rest, "\n")[1:] { // skip the separator
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			break
		}
		rows = append(rows, strings.Split(strings.Trim(line, "|"), "|"))
	}
	return rows
}

// TestGuardsAreNamed checks that docs/development.md names exactly the guards here.
func TestGuardsAreNamed(t *testing.T) {
	var have []string
	for _, f := range goFiles(t) {
		if f.pkg != "internal/boundary" {
			continue
		}
		for _, decl := range f.ast.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && strings.HasPrefix(fn.Name.Name, "Test") {
				have = append(have, fn.Name.Name)
			}
		}
	}
	var named []string
	for _, name := range names(read(t, rulesFile)) {
		if regexp.MustCompile(`^Test[A-Z]\w*$`).MatchString(name) {
			named = append(named, name)
		}
	}
	slices.Sort(have)
	slices.Sort(named)
	if named = slices.Compact(named); !slices.Equal(have, named) {
		t.Errorf("docs/development.md names guards %v, internal/boundary has %v", named, have)
	}
}

// TestTablesMatch checks the dependency table and the owners in the
// ownership table of docs/development.md against the code.
func TestTablesMatch(t *testing.T) {
	documented := map[string][]string{"internal/boundary": {}} // tests only; not in the table
	for _, row := range table(t, "| Package | May import (internal) |") {
		for _, pkg := range names(row[0]) {
			if !strings.HasPrefix(pkg, "cmd/") {
				pkg = "internal/" + pkg
			}
			documented[pkg] = names(row[1])
			if strings.TrimSpace(row[1]) == "anything" {
				documented[pkg] = nil
			}
		}
	}
	if !maps.EqualFunc(documented, allowed, func(a, b []string) bool { return (a == nil) == (b == nil) && slices.Equal(a, b) }) {
		t.Errorf("docs/development.md documents imports %v, the guard allows %v", documented, allowed)
	}
	packages := imports(t)
	for _, row := range table(t, "| Logic | Used by | Lives in |") {
		for _, owner := range names(row[2]) {
			if _, ok := packages["internal/"+owner]; !ok {
				t.Errorf("docs/development.md names the owner %s, which is not a package", owner)
			}
		}
	}
}
