//go:build formal

package frameproof

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"strconv"
	"strings"
)

// Symbolic execution for loop-free byte-slice operations in history and paste
// handling. Each byte is represented by its absolute position in the input
// stream (-1 means uninitialized). Expressions carry explicit Go value kinds
// so signed/unsigned overflow checks never depend on variable naming.

type valKind int

const (
	kindInt valKind = iota
	kindUint64
	kindBool
	kindUntypedInt
)

func (k valKind) smtSort() string {
	if k == kindBool {
		return "Bool"
	}
	return "Int"
}

type symVal struct {
	expr string
	kind valKind
}

type sliceView struct {
	store                    int
	offset, length, capacity string
}
type byteMap func(string) string

type sliceState struct {
	vars   map[string]symVal
	views  map[string]sliceView
	memory map[int]byteMap
	path   string
	proof  *sliceProof
}

type sliceProof struct {
	defs            strings.Builder
	checks, returns []string
	allocLimit      string
	next            int
}

const (
	minInt64  = "(- 9223372036854775808)"
	maxInt64  = "9223372036854775807"
	maxUint64 = "18446744073709551615"
)

func term(op string, args ...string) string { return "(" + op + " " + strings.Join(args, " ") + ")" }
func plus(x, y string) string               { return term("+", x, y) }
func minus(x, y string) string              { return term("-", x, y) }
func same(x, y string) string               { return term("=", x, y) }
func choose(b, x, y string) string          { return term("ite", b, x, y) }
func smaller(x, y string) string            { return choose(term("<", x, y), x, y) }
func larger(x, y string) string             { return choose(term(">", x, y), x, y) }

func resolveIntKind(a, b valKind) valKind {
	if a == kindBool || b == kindBool {
		panic("boolean used in integer operation")
	}
	if a == kindUntypedInt {
		if b == kindUntypedInt {
			return kindInt
		}
		return b
	}
	if b == kindUntypedInt {
		return a
	}
	if a != b {
		panic(fmt.Sprintf("mismatched integer kinds %d vs %d", a, b))
	}
	return a
}

func (s sliceState) bind(kind, expr string) string {
	s.proof.next++
	id := fmt.Sprintf("tmp%d", s.proof.next)
	fmt.Fprintf(&s.proof.defs, "(define-fun %s () %s %s)\n", id, kind, expr)
	return id
}

func (s sliceState) bindVal(k valKind, expr string) symVal {
	if k == kindUntypedInt {
		k = kindInt
	}
	return symVal{expr: s.bind(k.smtSort(), expr), kind: k}
}

func (s sliceState) require(expr string) {
	s.proof.checks = append(s.proof.checks, term("=>", s.path, expr))
}

func (s sliceState) requireRepresentable(k valKind, expr string) {
	switch k {
	case kindUint64:
		s.require(term("<=", "0", expr, maxUint64))
	case kindInt, kindUntypedInt:
		s.require(term("<=", minInt64, expr, maxInt64))
	default:
		panic("non-numeric representability check")
	}
}

func (s sliceState) branch(cond string) sliceState {
	return sliceState{
		vars:   maps.Clone(s.vars),
		views:  maps.Clone(s.views),
		memory: maps.Clone(s.memory),
		path:   s.bind("Bool", term("and", s.path, cond)),
		proof:  s.proof,
	}
}

func symbol(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return symbol(v.X) + "." + v.Sel.Name
	}
	panic("expected named value")
}

func (s sliceState) isSliceExpr(e ast.Expr) bool {
	switch v := e.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		_, ok := s.views[symbol(v)]
		return ok
	case *ast.SliceExpr:
		return true
	case *ast.CallExpr:
		name := symbol(v.Fun)
		return name == "make" || name == "append"
	}
	return false
}

func (s sliceState) value(e ast.Expr) symVal {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseUint(v.Value, 0, 63)
			if err == nil {
				return symVal{strconv.FormatUint(n, 10), kindUntypedInt}
			}
		}
	case *ast.Ident, *ast.SelectorExpr:
		if x, ok := s.vars[symbol(v)]; ok {
			return x
		}
	case *ast.ParenExpr:
		return s.value(v.X)
	case *ast.BinaryExpr:
		a, b := s.value(v.X), s.value(v.Y)
		switch v.Op {
		case token.LOR, token.LAND:
			if a.kind != kindBool || b.kind != kindBool {
				panic("non-bool operand to logical operator")
			}
			op := "or"
			if v.Op == token.LAND {
				op = "and"
			}
			// Supported guard operands are side-effect free.
			return symVal{term(op, a.expr, b.expr), kindBool}
		case token.EQL, token.NEQ:
			if a.kind == kindBool && b.kind == kindBool {
				if v.Op == token.EQL {
					return symVal{same(a.expr, b.expr), kindBool}
				}
				return symVal{term("distinct", a.expr, b.expr), kindBool}
			}
			_ = resolveIntKind(a.kind, b.kind)
			if v.Op == token.EQL {
				return symVal{same(a.expr, b.expr), kindBool}
			}
			return symVal{term("distinct", a.expr, b.expr), kindBool}
		case token.LSS, token.GTR, token.GEQ, token.LEQ:
			_ = resolveIntKind(a.kind, b.kind)
			return symVal{term(v.Op.String(), a.expr, b.expr), kindBool}
		case token.ADD, token.SUB, token.MUL:
			k := resolveIntKind(a.kind, b.kind)
			val := term(v.Op.String(), a.expr, b.expr)
			s.requireRepresentable(k, val)
			return symVal{val, k}
		case token.REM:
			k := resolveIntKind(a.kind, b.kind)
			// Both operands are nonnegative, and at most one wrap is possible.
			s.require(term("and", term(">", b.expr, "0"), term("<=", "0", a.expr), term("<", a.expr, plus(b.expr, b.expr))))
			return symVal{choose(term("<", a.expr, b.expr), a.expr, minus(a.expr, b.expr)), k}
		}
	case *ast.CallExpr:
		switch symbol(v.Fun) {
		case "bytes.LastIndexByte":
			prefix := s.view(v.Args[0])
			if v.Args[1].(*ast.BasicLit).Value != `'\n'` || prefix.store != 0 {
				panic("unsupported delimiter search")
			}
			s.require(term("and", same(prefix.offset, "0"), same(prefix.length, "bound"), term("<", "0", "bound", "size")))
			return symVal{"last", kindInt}
		case "len":
			return symVal{s.view(v.Args[0]).length, kindInt}
		case "cap":
			return symVal{s.view(v.Args[0]).capacity, kindInt}
		case "int":
			x := s.value(v.Args[0])
			if x.kind == kindBool {
				panic("int(bool)")
			}
			if x.kind == kindUint64 {
				s.require(term("<=", "0", x.expr, maxInt64))
			} else {
				s.require(term("<=", minInt64, x.expr, maxInt64))
			}
			return symVal{x.expr, kindInt}
		case "uint64":
			x := s.value(v.Args[0])
			if x.kind == kindBool {
				panic("uint64(bool)")
			}
			s.require(term("<=", "0", x.expr, maxUint64))
			return symVal{x.expr, kindUint64}
		case "minInt":
			a, b := s.value(v.Args[0]), s.value(v.Args[1])
			k := resolveIntKind(a.kind, b.kind)
			if k != kindInt {
				panic("minInt expects int")
			}
			return symVal{smaller(a.expr, b.expr), kindInt}
		case "max":
			if len(v.Args) == 2 {
				a, b := s.value(v.Args[0]), s.value(v.Args[1])
				k := resolveIntKind(a.kind, b.kind)
				return symVal{larger(a.expr, b.expr), k}
			}
		case "copy":
			return symVal{s.copyBytes(s.view(v.Args[0]), s.view(v.Args[1])), kindInt}
		}
	}
	panic(fmt.Sprintf("unsupported expression %T at %d", e, e.Pos()))
}

func (s sliceState) intExpr(e ast.Expr) string {
	v := s.value(e)
	if v.kind != kindInt && v.kind != kindUntypedInt {
		panic("expected int expression")
	}
	return v.expr
}

func (s sliceState) boolExpr(e ast.Expr) string {
	v := s.value(e)
	if v.kind != kindBool {
		panic("expected bool expression")
	}
	return v.expr
}

func (s sliceState) view(e ast.Expr) sliceView {
	switch v := e.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		if x, ok := s.views[symbol(v)]; ok {
			return x
		}
	case *ast.SliceExpr:
		if v.Slice3 {
			panic("three-index slice")
		}
		base := s.view(v.X)
		lo, hi := "0", base.length
		if v.Low != nil {
			lo = s.intExpr(v.Low)
		}
		if v.High != nil {
			hi = s.intExpr(v.High)
		}
		s.require(term("<=", "0", lo, hi, base.capacity))
		return sliceView{base.store, plus(base.offset, lo), minus(hi, lo), minus(base.capacity, lo)}
	case *ast.CallExpr:
		switch symbol(v.Fun) {
		case "make":
			a := v.Args[0].(*ast.ArrayType)
			if a.Len != nil || symbol(a.Elt) != "byte" {
				panic("unsupported allocation")
			}
			n := s.intExpr(v.Args[1])
			c := n
			if len(v.Args) == 3 {
				c = s.intExpr(v.Args[2])
			}
			upper := s.proof.allocLimit
			if upper == "" {
				upper = maxInt64
			}
			s.require(term("<=", "0", n, c, upper))
			id := len(s.memory)
			s.memory[id] = func(string) string { return "(- 1)" }
			return sliceView{id, "0", n, c}
		case "append":
			if !v.Ellipsis.IsValid() || len(v.Args) != 2 {
				panic("expected slice append")
			}
			dst, src := s.view(v.Args[0]), s.view(v.Args[1])
			end := s.bind("Int", plus(dst.length, src.length))
			// A reallocation would make Go's implementation-specific capacity
			// growth relevant. Prove the explicit reservation always suffices.
			s.require(term("<=", end, dst.capacity))
			s.copyBytes(sliceView{dst.store, plus(dst.offset, dst.length), src.length, src.length}, src)
			dst.length = end
			return dst
		}
	}
	panic(fmt.Sprintf("unsupported slice at %d", e.Pos()))
}

func (s sliceState) copyBytes(dst, src sliceView) string {
	n := s.bind("Int", smaller(dst.length, src.length))
	old, in := s.memory[dst.store], s.memory[src.store]
	s.memory[dst.store] = func(i string) string {
		j := minus(i, dst.offset)
		return choose(term("and", term("<=", "0", j), term("<", j, n)), in(plus(src.offset, j)), old(i))
	}
	return n
}

func (s sliceState) assign(a *ast.AssignStmt) {
	if len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		panic("parallel assignment")
	}
	id, x := symbol(a.Lhs[0]), a.Rhs[0]
	if a.Tok != token.ASSIGN && a.Tok != token.DEFINE && a.Tok != token.ADD_ASSIGN {
		panic("assignment operator")
	}
	if id == "historyLimit" || id == "t.produced" || (id == "offset" && s.vars["offset"].expr == "offset") {
		panic("unexpected assignment")
	}
	if a.Tok == token.DEFINE {
		if _, ok := s.vars[id]; ok {
			panic("unexpected shadowing")
		}
		if _, ok := s.views[id]; ok {
			panic("unexpected shadowing")
		}
	}
	if s.isSliceExpr(x) {
		if a.Tok == token.ADD_ASSIGN {
			panic("slice addition")
		}
		if _, isScalar := s.vars[id]; isScalar {
			panic("cannot assign slice to scalar")
		}
		s.views[id] = s.view(x)
		return
	}
	if _, isSlice := s.views[id]; isSlice {
		panic("cannot assign scalar to slice")
	}
	val := s.value(x)
	if a.Tok == token.ADD_ASSIGN {
		lhs, ok := s.vars[id]
		if !ok {
			panic("undefined += target")
		}
		k := resolveIntKind(lhs.kind, val.kind)
		if k != lhs.kind {
			panic("+= type mismatch")
		}
		sum := plus(lhs.expr, val.expr)
		s.requireRepresentable(k, sum)
		s.vars[id] = s.bindVal(k, sum)
		return
	}
	if a.Tok == token.ASSIGN {
		lhs, ok := s.vars[id]
		if !ok {
			panic("undefined assignment target: " + id)
		}
		if lhs.kind == kindBool {
			if val.kind != kindBool {
				panic("assign non-bool to bool")
			}
			s.vars[id] = s.bindVal(kindBool, val.expr)
			return
		}
		k := resolveIntKind(lhs.kind, val.kind)
		if k != lhs.kind {
			panic("assignment kind mismatch for " + id)
		}
		s.vars[id] = s.bindVal(k, val.expr)
		return
	}
	s.vars[id] = s.bindVal(val.kind, val.expr)
}

// Run each branch with a private environment and immutable backing-store
// functions. Only variables in scope before an if escape its branches.
func (s sliceState) run(stmts []ast.Stmt, resumeOuter func(sliceState), done func(sliceState, []ast.Expr)) {
	for i, stmt := range stmts {
		switch v := stmt.(type) {
		case *ast.AssignStmt:
			s.assign(v)
		case *ast.ExprStmt:
			call := v.X.(*ast.CallExpr)
			switch symbol(call.Fun) {
			case "copy":
				s.value(call)
			case "t.restore.observe":
				// Checkpoint processing is assumed read-only on the supplied bytes.
				x := s.view(call.Args[0])
				idx := s.vars["index"].expr
				obs := s.vars["observed"]
				s.require(term("=>", term("<=", "0", idx, minus(x.length, "1")), same(s.memory[x.store](plus(x.offset, idx)), plus(obs.expr, idx))))
				nextObs := plus(obs.expr, x.length)
				s.requireRepresentable(obs.kind, nextObs)
				s.vars["observed"] = s.bindVal(obs.kind, nextObs)
			default:
				panic("unknown statement call")
			}
		case *ast.ReturnStmt:
			done(s, v.Results)
			return
		case *ast.IfStmt:
			local := s.branch("true")
			if v.Init != nil {
				local.assign(v.Init.(*ast.AssignStmt))
			}
			cond := local.boolExpr(v.Cond)
			resume := func(b sliceState) {
				for id := range b.vars {
					if _, ok := s.vars[id]; !ok {
						delete(b.vars, id)
					}
				}
				for id := range b.views {
					if _, ok := s.views[id]; !ok {
						delete(b.views, id)
					}
				}
				b.run(stmts[i+1:], resumeOuter, done)
			}
			yes, no := local.branch(cond), local.branch(term("not", cond))
			yes.run(v.Body.List, resume, done)
			if v.Else == nil {
				resume(no)
			} else {
				no.run(v.Else.(*ast.BlockStmt).List, resume, done)
			}
			return
		default:
			panic(fmt.Sprintf("unsupported statement %T", stmt))
		}
	}
	resumeOuter(s)
}

// verify proves all path-guarded requirements hold and additionally checks that
// every non-vacuity reachability witness is satisfiable under assumptions.
func (s sliceState) verify(src proofSource, label, assumptions string, reach ...string) {
	s.require(term("or", s.proof.returns...))
	var q strings.Builder
	q.WriteString(assumptions)
	q.WriteString(s.proof.defs.String())
	q.WriteString("\n")
	want := []string{}
	if len(reach) == 0 {
		q.WriteString("(check-sat)\n")
		want = append(want, "sat")
	} else {
		for _, cond := range reach {
			fmt.Fprintf(&q, "(push 1)\n(assert %s)\n(check-sat)\n(pop 1)\n", cond)
			want = append(want, "sat")
		}
	}
	q.WriteString("(assert (not " + term("and", s.proof.checks...) + "))\n(check-sat)\n")
	want = append(want, "unsat")
	src.proveExpect(label, q.String(), want)
}

func (s sliceState) execute(src string, done func(sliceState, []ast.Expr)) {
	f, err := parser.ParseFile(token.NewFileSet(), "", "package p\n"+src, 0)
	if err != nil {
		panic(err)
	}
	finish := func(b sliceState, x []ast.Expr) {
		b.proof.returns = append(b.proof.returns, b.path)
		done(b, x)
	}
	s.run(f.Decls[0].(*ast.FuncDecl).Body.List, func(b sliceState) { finish(b, nil) }, finish)
}
