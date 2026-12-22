//go:build formal

// Emit SMT definitions for a deliberately small, side-effect-free Go subset.
// Unknown syntax or mismatched types terminate extraction before any proof runs.
package formal

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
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

type goType int

const (
	typeInt64 goType = iota // 64-bit signed Go int / int64
	typeDuration
	typeUntypedInt
	typeFloat32
	typeFloat64
	typeBool
	typeTime // time.Time represented only via its int64 UnixNano()
)

func (g goType) smtSort() string {
	switch g {
	case typeInt64, typeDuration, typeUntypedInt, typeTime:
		return "(_ BitVec 64)"
	case typeFloat32:
		return "(_ FloatingPoint 8 24)"
	case typeFloat64:
		return "(_ FloatingPoint 11 53)"
	case typeBool:
		return "Bool"
	default:
		panic("unsupported sort")
	}
}

func (g goType) isSigned64() bool {
	return g == typeInt64 || g == typeDuration || g == typeUntypedInt
}

func resolveSigned64(a, b goType) goType {
	if !a.isSigned64() || !b.isSigned64() {
		panic("expected signed 64-bit integer operands")
	}
	if a == typeUntypedInt {
		return b
	}
	if b == typeUntypedInt {
		return a
	}
	if a != b {
		panic(fmt.Sprintf("mismatched integer types %d vs %d", a, b))
	}
	return a
}

type typedExpr struct {
	smt string
	typ goType
}

type funcSig struct {
	params []goType
	ret    goType
}

type env struct {
	vars  map[string]typedExpr
	funcs map[string]funcSig
}

func (e env) clone() env {
	vars := make(map[string]typedExpr, len(e.vars))
	for k, v := range e.vars {
		vars[k] = v
	}
	return env{vars: vars, funcs: e.funcs}
}

func bv(n uint64) string                    { return fmt.Sprintf("(_ bv%d 64)", n) }
func op(name string, args ...string) string { return "(" + name + " " + strings.Join(args, " ") + ")" }

func goFloatMinMax(isMax bool, a, b string) string {
	nan := "(_ NaN 11 53)"
	eitherNaN := op("or", op("fp.isNaN", a), op("fp.isNaN", b))
	bothZero := op("and", op("fp.isZero", a), op("fp.isZero", b))
	if isMax {
		zeroPick := op("ite", op("fp.isPositive", a), a, b)
		return op("ite", eitherNaN, nan, op("ite", bothZero, zeroPick, op("fp.max", a, b)))
	}
	zeroPick := op("ite", op("fp.isNegative", a), a, b)
	return op("ite", eitherNaN, nan, op("ite", bothZero, zeroPick, op("fp.min", a, b)))
}

func (e env) coerceFloat64(x typedExpr) string {
	switch x.typ {
	case typeFloat64:
		return x.smt
	case typeUntypedInt:
		return op("(_ to_fp 11 53)", "RNE", x.smt)
	default:
		panic("expected float64 or untyped int")
	}
}

func (e env) expr(x ast.Expr) typedExpr {
	switch v := x.(type) {
	case *ast.Ident:
		if val, ok := e.vars[v.Name]; ok {
			return val
		}
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseUint(v.Value, 0, 63)
			if err == nil {
				return typedExpr{bv(n), typeUntypedInt}
			}
		}
	case *ast.ParenExpr:
		return e.expr(v.X)
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "time" {
			switch v.Sel.Name {
			case "Second":
				return typedExpr{bv(1000000000), typeDuration}
			case "Millisecond":
				return typedExpr{bv(1000000), typeDuration}
			case "Microsecond":
				return typedExpr{bv(1000), typeDuration}
			}
		}
	case *ast.UnaryExpr:
		arg := e.expr(v.X)
		if v.Op == token.SUB {
			if !arg.typ.isSigned64() {
				panic("negation requires signed 64-bit integer")
			}
			return typedExpr{op("bvneg", arg.smt), arg.typ}
		}
		if v.Op == token.NOT {
			if arg.typ != typeBool {
				panic("logical not requires bool")
			}
			return typedExpr{op("not", arg.smt), typeBool}
		}
	case *ast.BinaryExpr:
		if c, ok := v.Y.(*ast.CallExpr); ok && (v.Op == token.LSS || v.Op == token.GTR) {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "float32" && len(c.Args) == 1 {
				lhs := e.expr(v.X)
				rhs := e.expr(c.Args[0])
				if lhs.typ != typeFloat32 || (rhs.typ != typeInt64 && rhs.typ != typeUntypedInt) {
					panic("float32 comparison requires float32 and signed int")
				}
				cmp := "fp.lt"
				if v.Op == token.GTR {
					cmp = "fp.gt"
				}
				return typedExpr{op(cmp, lhs.smt, op("(_ to_fp 8 24)", "RNE", rhs.smt)), typeBool}
			}
		}
		lhs, rhs := e.expr(v.X), e.expr(v.Y)
		switch v.Op {
		case token.LAND, token.LOR:
			if lhs.typ != typeBool || rhs.typ != typeBool {
				panic("boolean operator requires bool operands")
			}
			name := "and"
			if v.Op == token.LOR {
				name = "or"
			}
			return typedExpr{op(name, lhs.smt, rhs.smt), typeBool}
		case token.GTR, token.LEQ, token.LSS, token.GEQ:
			_ = resolveSigned64(lhs.typ, rhs.typ)
			name := map[token.Token]string{token.GTR: "bvsgt", token.LEQ: "bvsle", token.LSS: "bvslt", token.GEQ: "bvsge"}[v.Op]
			return typedExpr{op(name, lhs.smt, rhs.smt), typeBool}
		case token.ADD, token.SUB, token.MUL, token.QUO, token.REM:
			resType := resolveSigned64(lhs.typ, rhs.typ)
			if v.Op == token.QUO {
				if rhs.typ != typeUntypedInt && rhs.typ != typeDuration {
					panic("division requires constant divisor")
				}
				if rhs.smt == bv(0) {
					panic("division by zero")
				}
			}
			if v.Op == token.REM {
				if rhs.smt == bv(0) {
					panic("remainder by zero")
				}
			}
			name := map[token.Token]string{
				token.ADD: "bvadd", token.SUB: "bvsub", token.MUL: "bvmul",
				token.QUO: "bvsdiv", token.REM: "bvsrem",
			}[v.Op]
			return typedExpr{op(name, lhs.smt, rhs.smt), resType}
		}
	case *ast.CallExpr:
		switch fn := v.Fun.(type) {
		case *ast.Ident:
			switch fn.Name {
			case "min", "max":
				if len(v.Args) != 2 {
					panic("min/max requires 2 arguments")
				}
				a, b := e.expr(v.Args[0]), e.expr(v.Args[1])
				if a.typ == typeFloat64 || b.typ == typeFloat64 {
					fa, fb := e.coerceFloat64(a), e.coerceFloat64(b)
					return typedExpr{goFloatMinMax(fn.Name == "max", fa, fb), typeFloat64}
				}
				resType := resolveSigned64(a.typ, b.typ)
				cmp := "bvslt"
				if fn.Name == "max" {
					cmp = "bvsgt"
				}
				return typedExpr{op("ite", op(cmp, a.smt, b.smt), a.smt, b.smt), resType}
			case "int64":
				if len(v.Args) == 1 {
					arg := e.expr(v.Args[0])
					if !arg.typ.isSigned64() {
						panic("int64 cast requires signed 64-bit integer")
					}
					return typedExpr{arg.smt, typeInt64}
				}
			case "float64":
				if len(v.Args) == 1 {
					arg := e.expr(v.Args[0])
					if !arg.typ.isSigned64() {
						panic("float64 cast requires signed 64-bit integer")
					}
					return typedExpr{op("(_ to_fp 11 53)", "RNE", arg.smt), typeFloat64}
				}
			default:
				if sig, ok := e.funcs[fn.Name]; ok && len(v.Args) == len(sig.params) {
					args := make([]string, len(v.Args))
					for i, a := range v.Args {
						av := e.expr(a)
						if sig.params[i].isSigned64() {
							_ = resolveSigned64(sig.params[i], av.typ)
						} else if av.typ != sig.params[i] {
							panic("call argument type mismatch")
						}
						args[i] = av.smt
					}
					return typedExpr{op(fn.Name, args...), sig.ret}
				}
			}
		case *ast.SelectorExpr:
			if id, ok := fn.X.(*ast.Ident); ok {
				if id.Name == "time" && fn.Sel.Name == "Duration" && len(v.Args) == 1 {
					arg := e.expr(v.Args[0])
					if !arg.typ.isSigned64() {
						panic("time.Duration cast requires signed 64-bit integer")
					}
					return typedExpr{arg.smt, typeDuration}
				}
				if recv, ok := e.vars[id.Name]; ok && recv.typ == typeTime && fn.Sel.Name == "UnixNano" && len(v.Args) == 0 {
					return typedExpr{recv.smt, typeInt64}
				}
			}
		}
	}
	panic(fmt.Sprintf("unsupported expression %T at %d", x, x.Pos()))
}

func checkReturnType(retType, got goType) {
	if retType.isSigned64() {
		_ = resolveSigned64(retType, got)
		return
	}
	if retType != got {
		panic(fmt.Sprintf("return type mismatch: want %d got %d", retType, got))
	}
}

func (e env) exec(stmts []ast.Stmt, retType goType, onFallthrough func(env) string) string {
	if len(stmts) == 0 {
		if onFallthrough == nil {
			panic("missing return")
		}
		return onFallthrough(e)
	}
	rest := stmts[1:]
	switch s := stmts[0].(type) {
	case *ast.ReturnStmt:
		if len(rest) != 0 || len(s.Results) != 1 {
			panic("unsupported return")
		}
		res := e.expr(s.Results[0])
		checkReturnType(retType, res.typ)
		return res.smt
	case *ast.AssignStmt:
		if len(s.Lhs) == 1 && len(s.Rhs) == 1 && (s.Tok == token.DEFINE || s.Tok == token.ASSIGN) {
			id := s.Lhs[0].(*ast.Ident).Name
			if id == "time" || id == "min" || id == "max" || id == "float32" || id == "float64" || id == "int64" {
				panic("shadowing")
			}
			prev, exists := e.vars[id]
			if exists != (s.Tok == token.ASSIGN) {
				panic("unexpected binding: " + id)
			}
			val := e.expr(s.Rhs[0])
			if exists {
				if prev.typ.isSigned64() {
					val.typ = resolveSigned64(prev.typ, val.typ)
				} else if prev.typ != val.typ {
					panic("assignment type mismatch")
				}
			}
			next := e.clone()
			next.vars[id] = val
			return next.exec(rest, retType, onFallthrough)
		}
	case *ast.IfStmt:
		if s.Init == nil && s.Else == nil {
			cond := e.expr(s.Cond)
			if cond.typ != typeBool {
				panic("if condition must be bool")
			}
			resume := func(branchEnv env) string {
				scoped := env{vars: make(map[string]typedExpr, len(e.vars)), funcs: e.funcs}
				for k := range e.vars {
					scoped.vars[k] = branchEnv.vars[k]
				}
				return scoped.exec(rest, retType, onFallthrough)
			}
			yes := e.clone().exec(s.Body.List, retType, resume)
			no := e.clone().exec(rest, retType, onFallthrough)
			return op("ite", cond.smt, yes, no)
		}
	}
	panic(fmt.Sprintf("unsupported statement %T", stmts[0]))
}

func parseGoType(x ast.Expr) goType {
	switch v := x.(type) {
	case *ast.Ident:
		switch v.Name {
		case "int", "int64":
			return typeInt64
		case "float32":
			return typeFloat32
		case "float64":
			return typeFloat64
		case "bool":
			return typeBool
		}
	case *ast.SelectorExpr:
		if id, ok := v.X.(*ast.Ident); ok && id.Name == "time" {
			switch v.Sel.Name {
			case "Duration":
				return typeDuration
			case "Time":
				return typeTime
			}
		}
	}
	panic("unsupported type")
}

func formalDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve gui_test.go path")
	}
	return filepath.Dir(file)
}

func TestGUIProofs(t *testing.T) {
	z3Path, err := exec.LookPath("z3")
	if err != nil {
		t.Fatalf("z3 is required for -tags=formal proofs: %v", err)
	}
	dir := formalDir(t)
	root := filepath.Clean(filepath.Join(dir, "..", ".."))
	paths := []string{
		filepath.Join(root, "internal", "goui", "ebiten_pacing.go"),
		filepath.Join(root, "internal", "goui", "ebiten_window.go"),
		filepath.Join(root, "internal", "goui", "ebiten_settings_scroll.go"),
		filepath.Join(root, "internal", "goui", "input.go"),
	}
	parsed := make([]*ast.File, 0, len(paths))
	for _, path := range paths {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "goui" {
			t.Fatalf("unexpected package %s in %s", f.Name.Name, path)
		}
		for _, imp := range f.Imports {
			if imp.Name != nil && (imp.Name.Name == "time" || imp.Name.Name == ".") {
				t.Fatalf("unexpected import alias in %s", path)
			}
		}
		parsed = append(parsed, f)
	}

	// Pass 1: extract top-level constants independent of declaration order.
	wantConsts := map[string]bool{
		"echoBypassRate":              true,
		"echoWaitOverhead":            true,
		"echoFixedOffsets":            true,
		"selectionAutoScrollMarginPx": true,
		"selectionAutoScrollRows":     true,
	}
	baseEnv := env{vars: map[string]typedExpr{}, funcs: map[string]funcSig{}}
	for _, f := range parsed {
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok || d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				v := spec.(*ast.ValueSpec)
				if len(v.Names) == 1 && wantConsts[v.Names[0].Name] {
					baseEnv.vars[v.Names[0].Name] = baseEnv.expr(v.Values[0])
				}
			}
		}
	}
	for name := range wantConsts {
		if _, ok := baseEnv.vars[name]; !ok {
			t.Fatalf("missing required constant %s", name)
		}
	}

	// Pass 2: extract target functions and tokenBucket.take's interval constant.
	wantFuncs := []string{
		"publicationPeriod",
		"nextRevealHold",
		"frameScheduleDelay",
		"echoWaitAllowed",
		"echoWaitBudget",
		"settingsScrollLimit",
		"settingsScrollClamp",
		"selectionAutoScrollDirection",
	}
	funcDecls := map[string]*ast.FuncDecl{}
	var intervalExpr ast.Expr
	for _, f := range parsed {
		for _, decl := range f.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if d.Recv != nil && d.Name.Name == "take" {
				if len(d.Body.List) > 0 {
					if ds, ok := d.Body.List[0].(*ast.DeclStmt); ok {
						if gd, ok := ds.Decl.(*ast.GenDecl); ok && gd.Tok == token.CONST && len(gd.Specs) == 1 {
							vs := gd.Specs[0].(*ast.ValueSpec)
							if len(vs.Names) == 1 && vs.Names[0].Name == "interval" {
								intervalExpr = vs.Values[0]
							}
						}
					}
				}
				continue
			}
			if d.Recv == nil && slices.Contains(wantFuncs, d.Name.Name) {
				funcDecls[d.Name.Name] = d
			}
		}
	}
	if intervalExpr == nil {
		t.Fatal("missing tokenBucket.take interval constant")
	}

	var program strings.Builder
	program.WriteString("(set-logic QF_FPBV)\n")
	intervalVal := baseEnv.expr(intervalExpr)
	if !intervalVal.typ.isSigned64() {
		t.Fatal("interval constant is not signed 64-bit")
	}
	fmt.Fprintf(&program, "(define-fun echoBypassInterval () (_ BitVec 64) %s)\n", intervalVal.smt)

	for _, name := range wantFuncs {
		d, ok := funcDecls[name]
		if !ok {
			t.Fatalf("missing required function %s", name)
		}
		if d.Type.Results == nil || len(d.Type.Results.List) != 1 {
			t.Fatalf("unexpected signature for %s", name)
		}
		e := baseEnv.clone()
		var params []string
		var paramTypes []goType
		for _, field := range d.Type.Params.List {
			gt := parseGoType(field.Type)
			for _, id := range field.Names {
				if id.Name == "time" || id.Name == "min" || id.Name == "max" || id.Name == "float32" || id.Name == "float64" {
					t.Fatalf("shadowed identifier %s in %s", id.Name, name)
				}
				params = append(params, "("+id.Name+" "+gt.smtSort()+")")
				paramTypes = append(paramTypes, gt)
				e.vars[id.Name] = typedExpr{id.Name, gt}
			}
		}
		retType := parseGoType(d.Type.Results.List[0].Type)
		bodySMT := e.exec(d.Body.List, retType, nil)
		fmt.Fprintf(&program, "(define-fun %s (%s) %s %s)\n",
			name, strings.Join(params, " "), retType.smtSort(), bodySMT)
		baseEnv.funcs[name] = funcSig{params: paramTypes, ret: retType}
	}

	spec, err := os.ReadFile(filepath.Join(dir, "gui.smt2"))
	if err != nil {
		t.Fatal(err)
	}
	program.Write(spec)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, z3Path, "-in")
	cmd.Stdin = strings.NewReader(program.String())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Z3 proof failed: %v: %s", err, out)
	}
	want := []string{
		"sat", "sat", "sat", "unsat", // publicationPeriod
		"sat", "sat", "unsat", // echoWaitAllowed
		"sat", "sat", "sat", "unsat", // echoWaitBudget
		"sat", "sat", "sat", "sat", "sat", "unsat", // selectionAutoScrollDirection
		"sat", "sat", "sat", "sat", "unsat", // nextRevealHold
		"sat", "sat", "sat", "sat", "sat", "unsat", // frameScheduleDelay
		"sat", "unsat", // tokenBucket interval rate bound
		"sat", "sat", "sat", "sat", "unsat", // settingsScrollClamp
	}
	got := strings.Fields(string(out))
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected Z3 output:\nwant: %v\ngot:  %v", want, got)
	}
}
