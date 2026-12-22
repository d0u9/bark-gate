package boundary

import (
	"go/ast"
	"testing"
)

// maxFuncLines is the function length limit (docs/development.md, "Changing code").
// Test files are not checked: their long functions are flat case tables.
const maxFuncLines = 60

func TestFunctionLength(t *testing.T) {
	for _, f := range goFiles(t) {
		if f.test {
			continue
		}
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if n := f.line(fn.End()) - f.line(fn.Pos()) + 1; n > maxFuncLines {
				t.Errorf("%s:%d: %s is %d lines, limit %d", f.path, f.line(fn.Pos()), fn.Name.Name, n, maxFuncLines)
			}
		}
	}
}
