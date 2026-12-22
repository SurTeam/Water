//go:build formal

package frameproof

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type functionSource struct {
	src  string
	body []ast.Stmt
}

func (s proofSource) functionSource(name string) functionSource {
	src := "package p\n" + s.decl[name]
	f, err := parser.ParseFile(token.NewFileSet(), "", src, 0)
	if err != nil || len(f.Decls) != 1 {
		s.t.Fatalf("cannot parse %s: %v", name, err)
	}
	return functionSource{src, f.Decls[0].(*ast.FuncDecl).Body.List}
}
func (f functionSource) text(n ast.Node) string { return f.src[n.Pos()-1 : n.End()-1] }
func (s proofSource) fragment(label, src, pattern string) {
	s.decl[label] = src
	s.rule(label, pattern)
}

var configFields = map[string]string{
	"c.Terminal.DefaultColumns": "cols", "c.Terminal.DefaultLines": "rows",
	"c.Startup.WindowColumns": "width", "c.Startup.WindowRows": "height",
	"c.Startup.WindowMinColumns": "minW", "c.Startup.WindowMinRows": "minH",
	"c.Terminal.ScrollbackLines": "active", "c.Terminal.InactiveScrollbackLines": "inactive",
	"c.UI.AgentLongRunNotificationSeconds": "agent", "c.UI.ShellLongRunNotificationSeconds": "shell",
}

func configField(x ast.Expr) string {
	name := symbol(x)
	if strings.HasPrefix(name, "u.") {
		name = "c.UI." + name[2:]
	}
	return configFields[name]
}

type configModel struct {
	proofSource
	code  strings.Builder
	state map[string]string
}

func (m *configModel) expr(x ast.Expr) string {
	switch v := x.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			if n, err := strconv.ParseInt(v.Value, 0, 64); err == nil {
				return strconv.FormatInt(n, 10)
			}
		}
	case *ast.Ident:
		if v.Name == "MaxScrollbackLines" {
			return "10000"
		}
	case *ast.SelectorExpr:
		if id := configField(v); id != "" {
			return m.state[id]
		}
	case *ast.CallExpr:
		if v.Ellipsis.IsValid() {
			break
		}
		args := []string{}
		for _, a := range v.Args {
			args = append(args, m.expr(a))
		}
		switch symbol(v.Fun) {
		case "min":
			if len(args) == 2 {
				return smaller(args[0], args[1])
			}
		case "max":
			if len(args) == 2 {
				return larger(args[0], args[1])
			}
		case "clamp":
			if len(args) == 3 {
				return term("clip", args...)
			}
		}
	}
	m.t.Fatalf("unsupported config expression %T", x)
	return ""
}

// Project the 10 modeled integer fields through AppConfig.Normalized and
// UIConfig.normalized, rejecting whole-struct escapes, unmodeled writes to
// those fields, and early returns.
func (m *configModel) run(f functionSource, receiver string) {
	m.fragment("return", f.text(f.body[len(f.body)-1]), "return "+receiver)
	for _, st := range f.body[:len(f.body)-1] {
		src := f.text(st)
		if a, ok := st.(*ast.AssignStmt); ok && a.Tok == token.ASSIGN && len(a.Lhs) == 1 && len(a.Rhs) == 1 {
			if id := configField(a.Lhs[0]); id != "" {
				m.state[id] = m.expr(a.Rhs[0])
				continue
			}
			if symbol(a.Lhs[0]) == "c.UI" {
				m.fragment("UI", src, "c.UI = c.UI.normalized()")
				m.run(m.functionSource("normalized"), "u")
				continue
			}
		}
		if strings.HasPrefix(src, "if c.Terminal.InactiveScrollbackLines") {
			m.fragment("cap", src, `if c.Terminal.InactiveScrollbackLines > c.Terminal.ScrollbackLines { c.Terminal.InactiveScrollbackLines = c.Terminal.ScrollbackLines }`)
			m.state["inactive"] = smaller(m.state["inactive"], m.state["active"])
			continue
		}
		if strings.Contains(src, "c.Shell.") {
			continue
		}
		ast.Inspect(st, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ReturnStmt, *ast.BranchStmt, *ast.DeferStmt, *ast.GoStmt:
				m.t.Fatalf("unsupported control flow: %s", src)
			case *ast.CallExpr:
				if method, ok := v.Fun.(*ast.SelectorExpr); ok {
					switch symbol(method.X) {
					case receiver, "c.UI", "c.Terminal", "c.Startup", "c.Shell", "c.Shortcuts":
						m.t.Fatalf("unmodelled method: %s", src)
					}
				}
			case *ast.SelectorExpr:
				name := symbol(v)
				if configField(v) != "" || name == "c.UI" || name == "c.Terminal" || name == "c.Startup" || name == "c.Shell" || strings.HasPrefix(name, "c.Shortcuts") {
					m.t.Fatalf("unmodelled access: %s", src)
				}
				return false
			case *ast.Ident:
				if v.Name == receiver {
					m.t.Fatalf("receiver escapes: %s", src)
				}
			}
			return true
		})
	}
}

// ConfigNormalize symbolically proves integer clamping bounds and idempotence
// for AppConfig.Normalized and UIConfig.normalized across all integer inputs.
func ConfigNormalize(t *testing.T) {
	s := readSource(t, "goconfig", "config", "Normalized", "clamp", "MaxScrollbackLines")
	s.decl["normalized"] = readSource(t, "goconfig", "ui", "normalized").decl["normalized"]
	s.rule("clamp", `func clamp(v,lo,hi int) int { if v<lo{return lo}; if v>hi{return hi}; return v }`)
	s.rule("MaxScrollbackLines", "MaxScrollbackLines = 10_000")
	m := configModel{proofSource: s, state: map[string]string{}}
	m.code.WriteString("(define-fun clip ((v Int)(lo Int)(hi Int)) Int (ite (< v lo) lo (ite (> v hi) hi v)))\n")
	ids := make([]string, 0, len(configFields))
	for _, id := range configFields {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		fmt.Fprintf(&m.code, "(declare-const %s Int)\n", id)
		m.state[id] = id
	}
	for pass := 1; pass <= 2; pass++ {
		m.run(s.functionSource("Normalized"), "c")
		for _, id := range ids {
			val := m.state[id]
			m.state[id] = fmt.Sprintf("%s%d", id, pass)
			fmt.Fprintf(&m.code, "(define-fun %s () Int %s)\n", m.state[id], val)
		}
	}
	// Non-vacuity reachability witnesses: underflow, overflow, cross-field
	// clamping (inactive > active, width < minW), and interior preservation.
	reach := []string{
		"(and (< minW 2) (< width minW) (> inactive active) (> agent 86400) (< shell 0))",
		"(and (> minW 512) (> active 10000) (= inactive 500) (<= 2 width 512))",
		"(and (<= 2 minW width 512) (<= 1 minH height 256) (<= 1 inactive active 10000) (<= 0 agent 86400) (<= 0 shell 86400))",
	}
	want := []string{}
	for _, cond := range reach {
		fmt.Fprintf(&m.code, "(push 1)\n(assert %s)\n(check-sat)\n(pop 1)\n", cond)
		want = append(want, "sat")
	}
	m.code.WriteString(`
(push 1)
(assert (not (and
  (= minW1 (clip minW 2 512)) (= minH1 (clip minH 1 256))
  (= width1 (clip width minW1 512)) (= height1 (clip height minH1 256))
  (= cols1 width1) (= rows1 height1)
  (= active1 (clip active 1 10000)) (= inactive1 (clip inactive 1 active1))
  (= agent1 (clip agent 0 86400)) (= shell1 (clip shell 0 86400)))))
(check-sat)
(pop 1)
(push 1)
(assert (not (and `)
	for _, id := range ids {
		fmt.Fprintf(&m.code, "(= %s1 %s2) ", id, id)
	}
	m.code.WriteString(")))\n(check-sat)\n(pop 1)\n")
	want = append(want, "unsat", "unsat")
	s.proveExpect("config normalization", m.code.String(), want)
}
