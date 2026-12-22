//go:build ignore

// List Go test functions (with exact func TestX(*testing.T) signatures) across
// tracked and untracked non-ignored *_test.go files, including build-tag metadata.
package main

import (
	"encoding/json"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"unicode"
	"unicode/utf8"
)

type fileEntry struct {
	FormalTag bool     `json:"formal_tag"`
	Tests     []string `json:"tests"`
}

func isTestingTParam(fn *ast.FuncDecl) bool {
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return false
	}
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	param := fn.Type.Params.List[0]
	if len(param.Names) > 1 {
		return false
	}
	star, ok := param.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "testing" && sel.Sel.Name == "T"
}

func hasFormalBuildTag(f *ast.File) bool {
	for _, cg := range f.Comments {
		if cg.Pos() >= f.Package {
			break
		}
		for _, c := range cg.List {
			expr, err := constraint.Parse(c.Text)
			if err != nil {
				continue
			}
			// True iff the file builds with tag "formal" and does not build without it.
			with := expr.Eval(func(tag string) bool { return tag == "formal" })
			without := expr.Eval(func(string) bool { return false })
			if with && !without {
				return true
			}
		}
	}
	return false
}

func main() {
	paths, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*_test.go").Output()
	if err != nil {
		panic(err)
	}
	entries := map[string]fileEntry{}
	for _, path := range strings.Split(string(paths), "\x00") {
		if path == "" || strings.HasPrefix(path, "third_party/") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		// git ls-files --cached also lists unstaged deletions.
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			panic(err)
		}
		var tests []string
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			tail, ok := strings.CutPrefix(name, "Test")
			first, _ := utf8.DecodeRuneInString(tail)
			if !ok || unicode.IsLower(first) || name == "TestMain" {
				continue
			}
			if !isTestingTParam(fn) {
				continue
			}
			tests = append(tests, name)
		}
		if len(tests) > 0 {
			entries[path] = fileEntry{
				FormalTag: hasFormalBuildTag(f),
				Tests:     tests,
			}
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(entries); err != nil {
		panic(err)
	}
}
