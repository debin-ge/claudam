package pve

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutationsHaveNoLibraryRetries(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			if strings.Trim(imp.Path.Value, "`\"") != "github.com/luthermonson/go-proxmox" {
				continue
			}
			alias := "proxmox"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "WithRetry" && alias == "." {
					t.Errorf("%s: retry belongs to reconciliation", fset.Position(id.Pos()))
				}
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithRetry" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
						t.Errorf("%s: retry belongs to reconciliation", fset.Position(sel.Pos()))
					}
				}
				return true
			})
		}
	}
}
