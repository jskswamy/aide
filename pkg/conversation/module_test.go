package conversation

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestNoInternalImports(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}
		for _, imp := range f.Imports {
			pkgPath, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(pkgPath, "github.com/jskswamy/aide/") &&
				!strings.HasPrefix(pkgPath, "github.com/jskswamy/aide/pkg/conversation") {
				t.Errorf("pkg/conversation file %s imports disallowed repo package %q", path, pkgPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking pkg/conversation: %v", err)
	}
}
