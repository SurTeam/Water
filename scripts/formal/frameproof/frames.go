//go:build formal

package frameproof

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// proofSource extracts top-level declarations from real Go source files so
// AST-to-SMT proofs analyze the repository code directly rather than a copy.
type proofSource struct {
	t      *testing.T
	decl   map[string]string
	values map[string]int
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve frameproof source path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
}

func readSource(t *testing.T, pkg, name string, only ...string) proofSource {
	t.Helper()
	return readFile(t, filepath.Join(repoRoot(t), "internal", pkg, name+".go"), only...)
}

func readFile(t *testing.T, file string, only ...string) proofSource {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, file, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := proofSource{t, map[string]string{}, map[string]int{}}
	add := func(name string, n ast.Node) {
		if len(only) > 0 && !slices.Contains(only, name) {
			return
		}
		if _, dup := s.decl[name]; dup {
			t.Fatalf("ambiguous declaration %s in %s", name, file)
		}
		s.decl[name] = string(src[fs.PositionFor(n.Pos(), false).Offset:fs.PositionFor(n.End(), false).Offset])
	}
	for _, d := range f.Decls {
		switch v := d.(type) {
		case *ast.FuncDecl:
			add(v.Name.Name, v)
		case *ast.GenDecl:
			for _, spec := range v.Specs {
				switch x := spec.(type) {
				case *ast.ValueSpec:
					for _, id := range x.Names {
						add(id.Name, x)
					}
				case *ast.TypeSpec:
					add(x.Name.Name, x)
				case *ast.ImportSpec:
					if x.Name != nil {
						t.Fatalf("unsupported import alias in %s", file)
					}
				}
			}
		}
	}
	for _, want := range only {
		if _, ok := s.decl[want]; !ok {
			t.Fatalf("missing declaration %s in %s", want, file)
		}
	}
	return s
}

func tokens(src string) []string {
	var sc scanner.Scanner
	sc.Init(token.NewFileSet().AddFile("", -1, len(src)), []byte(src), nil, 0)
	var result []string
	for {
		_, kind, lit := sc.Scan()
		if kind == token.EOF {
			return result
		}
		if kind == token.SEMICOLON || lit == "" {
			lit = kind.String()
		}
		if kind == token.RBRACE && len(result) > 0 && result[len(result)-1] == ";" {
			result = result[:len(result)-1]
		}
		result = append(result, lit)
	}
}

// rule checks small helper signatures or constant definitions where the
// symbolic executor relies on their exact shape, extracting _N* constants.
func (s proofSource) rule(name, pattern string) {
	s.t.Helper()
	actual := tokens(s.decl[name])
	expected := tokens(pattern)
	if len(actual) != len(expected) {
		s.t.Fatalf("%s: proof rule expects %d tokens, got %d", name, len(expected), len(actual))
	}
	for i, want := range expected {
		got := actual[i]
		if strings.HasPrefix(want, "_N") {
			n, err := strconv.Atoi(got)
			if err != nil || n < 0 || strconv.Itoa(n) != got {
				s.t.Fatalf("%s: invalid constant %s", name, got)
			}
			if old, ok := s.values[want]; ok && old != n {
				s.t.Fatalf("%s: inconsistent %s", name, want)
			}
			s.values[want] = n
		} else if got != want {
			s.t.Fatalf("%s token %d: expected %q, got %q", name, i, want, got)
		}
	}
}

func (s proofSource) proveExpect(label, spec string, want []string) {
	s.t.Helper()
	z3Path, err := exec.LookPath("z3")
	if err != nil {
		s.t.Fatalf("z3 is required for -tags=formal proofs: %v", err)
	}
	var b strings.Builder
	b.WriteString("(set-logic QF_LIA)\n")
	names := make([]string, 0, len(s.values))
	for name := range s.values {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&b, "(define-fun %s () Int %d)\n", name, s.values[name])
	}
	b.WriteString(spec)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, z3Path, "-in")
	cmd.Stdin = strings.NewReader(b.String())
	out, err := cmd.CombinedOutput()
	got := strings.Fields(string(out))
	if err != nil || !slices.Equal(got, want) {
		s.t.Fatalf("%s: expected %v, got %v (%v)\nraw output:\n%s", label, want, got, err, out)
	}
}
