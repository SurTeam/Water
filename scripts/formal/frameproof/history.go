//go:build formal

package frameproof

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// The induction hypothesis describes all live logical bytes using one
// arbitrary byte index. Before the ring fills it starts at physical zero.
// Once full its oldest byte may occupy any slot. A fresh terminal satisfies
// these assumptions with length, start, capacity and head all zero.
const ringState = `
(define-fun limit () Int (* _Nmib 1048576))
(declare-const base Int)
(declare-const used Int)
(declare-const capacity Int)
(declare-const head Int)
(declare-const idx Int)
(define-fun end () Int (+ base used))
(assert (<= 0 base end 18446744073709551615))
(assert (<= 0 used capacity limit))
(assert (ite (= used limit) (and (<= 0 head) (< head used))
                             (and (= head 0) (= base 0))))
`

func ring() sliceState {
	return sliceState{
		vars: map[string]symVal{
			"t.start":       {"base", kindUint64},
			"t.historyHead": {"head", kindInt},
			"historyLimit":  {"limit", kindUntypedInt},
			"index":         {"idx", kindInt},
			"observed":      {"base", kindUint64},
		},
		views: map[string]sliceView{"t.history": {0, "0", "used", "capacity"}},
		memory: map[int]byteMap{0: func(i string) string {
			pos := minus(i, "head")
			return choose(term("<", i, "used"), plus("base", choose(term("<", pos, "0"), plus(pos, "used"), pos)), "(- 1)")
		}},
		path:  "true",
		proof: &sliceProof{allocLimit: "limit"},
	}
}

func proveAppend(src proofSource) {
	s := ring()
	s.vars["t.produced"] = symVal{"produced", kindUint64}
	s.views["data"] = sliceView{1, "0", "added", "added"}
	s.memory[1] = func(i string) string { return plus("end", i) }
	s.execute(src.decl["appendHistoryLocked"], func(b sliceState, _ []ast.Expr) {
		v := b.views["t.history"]
		h, start := b.vars["t.historyHead"].expr, b.vars["t.start"].expr
		b.require(term("and", same(start, "expectedStart"), same(b.vars["observed"].expr, start),
			same(v.length, "retained"), term("<=", "0", v.length, v.capacity, "limit"),
			choose(same("retained", "limit"), term("and", term("<=", "0", h), term("<", h, "limit")), same(h, "0"))))
		// Arbitrary retained byte must originate at its absolute stream offset.
		slot := plus(h, "idx")
		physical := choose(term("<", slot, "retained"), slot, minus(slot, "retained"))
		actual := b.memory[v.store](plus(v.offset, physical))
		b.require(term("=>", term("and", term("<=", "0", "idx"), term("<", "idx", "retained")), same(actual, plus(start, "idx"))))
	})
	s.verify(src, "appendHistoryLocked", ringState+`
(declare-const added Int)
(define-fun produced () Int (+ end added))
; No wrap of the caller's uint64 output counter or Go's 64-bit int length sum.
(assert (and (<= 0 added) (<= (+ used added) 9223372036854775807)
             (<= produced 18446744073709551615)))
(define-fun retained () Int (ite (< produced limit) produced limit))
(define-fun expectedStart () Int (- produced retained))
`,
		"(= added 0)",
		"(and (> added 0) (< (+ used added) limit))",
		"(and (> added 0) (< added limit) (> (+ used added) limit) (> head 0))",
		"(and (>= added limit) (> used 0))",
	)
}

func proveSnapshot(src proofSource) {
	s := ring()
	s.vars["t.produced"] = symVal{"end", kindUint64}
	s.vars["offset"] = symVal{"offset", kindUint64}
	original := s.memory[0]
	s.execute(src.decl["copyHistoryLocked"], func(b sliceState, results []ast.Expr) {
		result := results[0]
		b.require(term("and", same(b.vars["t.start"].expr, "base"), same(b.vars["t.historyHead"].expr, "head"), fmt.Sprint(b.views["t.history"] == (sliceView{0, "0", "used", "capacity"}))))
		b.require(term("=>", term("and", term("<=", "0", "idx"), term("<", "idx", "used")), same(b.memory[0]("idx"), original("idx"))))
		if id, ok := result.(*ast.Ident); ok && id.Name == "nil" {
			b.require(same("offset", "end"))
			return
		}
		v := b.view(result)
		// make creates fresh stores. No view into the ring may escape.
		b.require(fmt.Sprint(v.store != 0))
		b.require(same(v.length, minus("end", "offset")))
		valid := term("and", term("<=", "0", "idx"), term("<", "idx", v.length))
		b.require(term("=>", valid, same(b.memory[v.store](plus(v.offset, "idx")), plus("offset", "idx"))))
	})
	s.verify(src, "copyHistoryLocked", ringState+"(declare-const offset Int)\n(assert (<= base offset end))\n",
		"(= offset end)",
		"(and (= used limit) (> head 0) (= offset base))",
		"(and (< used limit) (< base offset) (< offset end))",
	)
}

// History proves ring append, snapshot readout, and attach offset clamping
// directly from the Go AST of internal/gosupervisor/{history,server}.go.
// The checkpoint parser is assumed not to mutate its input.
func History(t *testing.T) {
	server := readSource(t, "gosupervisor", "server", "minInt", "historyLimit", "attach")
	server.rule("minInt", `func minInt(a,b int)int{if a<b{return a};return b}`)
	server.rule("historyLimit", "historyLimit=_Nmib*1024*1024")
	if server.values["_Nmib"] != 2 {
		t.Fatal("expected 2 MiB history limit")
	}
	history := readSource(t, "gosupervisor", "history", "appendHistoryLocked", "copyHistoryLocked")
	history.values = server.values
	for name, signature := range map[string]string{
		"appendHistoryLocked": "func(t *terminal)appendHistoryLocked(data []byte)",
		"copyHistoryLocked":   "func(t *terminal)copyHistoryLocked(offset uint64)[]byte",
	} {
		history.decl["signature"], _, _ = strings.Cut(history.decl[name], "{")
		history.rule("signature", signature)
	}
	proveAppend(history)
	proveSnapshot(history)
	proveAttach(server)
}

// proveAttach locates the offset-clamping block between reading (t.start,
// t.produced) under t.mu and calling t.copyHistoryLocked(offset), then
// symbolically executes it over arbitrary uint64 requested offsets.
func proveAttach(server proofSource) {
	fs := token.NewFileSet()
	source := "package p\n" + server.decl["attach"]
	f, err := parser.ParseFile(fs, "", source, 0)
	if err != nil {
		server.t.Fatal(err)
	}
	fn := f.Decls[0].(*ast.FuncDecl)
	stmts := fn.Body.List
	stmtText := func(st ast.Stmt) string {
		return source[fs.PositionFor(st.Pos(), false).Offset:fs.PositionFor(st.End(), false).Offset]
	}
	norm := func(st ast.Stmt) string {
		return strings.TrimSuffix(strings.Join(tokens(stmtText(st)), " "), " ;")
	}

	iLock, iRead, iReplay := -1, -1, -1
	for i, st := range stmts {
		switch norm(st) {
		case "t . mu . Lock ( )":
			iLock = i
		case "start , produced := t . start , t . produced":
			iRead = i
		case "replay := t . copyHistoryLocked ( offset )":
			iReplay = i
		}
	}
	if iLock < 0 || iRead <= iLock || iReplay <= iRead {
		server.t.Fatalf("attach structure changed: lock=%d read=%d replay=%d", iLock, iRead, iReplay)
	}
	// Collect the clamping statements and ensure nothing else between iRead
	// and iReplay mutates start, produced, offset, or truncated.
	var clampStmts []string
	var postClamp []ast.Stmt
	inPost := false
	for _, st := range stmts[iRead+1 : iReplay] {
		tok := norm(st)
		if !inPost && tok == "exited , code := t . exited , t . exitCode" {
			continue
		}
		if tok == "var restore [ ] byte" {
			inPost = true
		}
		if inPost {
			postClamp = append(postClamp, st)
		} else {
			clampStmts = append(clampStmts, stmtText(st))
		}
	}
	if len(clampStmts) == 0 {
		server.t.Fatal("attach missing offset clamping statements")
	}
	for _, st := range postClamp {
		ast.Inspect(st, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ReturnStmt, *ast.BranchStmt:
				server.t.Fatalf("unexpected control flow before copyHistoryLocked: %s", stmtText(st))
			case *ast.AssignStmt:
				for _, lhs := range v.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && (id.Name == "start" || id.Name == "produced" || id.Name == "offset" || id.Name == "truncated") {
						server.t.Fatalf("mutation of %s after clamp: %s", id.Name, stmtText(st))
					}
				}
			}
			return true
		})
	}
	s := ring()
	s.vars["start"] = symVal{"base", kindUint64}
	s.vars["produced"] = symVal{"end", kindUint64}
	s.vars["req.Offset"] = symVal{"requested", kindUint64}
	s.execute("func clamp(){\n"+strings.Join(clampStmts, "\n")+"\n}", func(b sliceState, x []ast.Expr) {
		if x != nil {
			server.t.Fatal("early return in attach offset clamp")
		}
		offset := b.vars["offset"].expr
		b.require(term("and",
			same(b.vars["truncated"].expr, term("<", "requested", "base")),
			same(offset, smaller("end", larger("base", "requested"))),
			term("<=", "base", offset, "end"),
			same(b.vars["produced"].expr, "end"),
		))
	})
	s.verify(server, "attach", ringState+"(declare-const requested Int)\n(assert (<= 0 requested 18446744073709551615))\n",
		"(< requested base)",
		"(and (<= base requested) (<= requested end))",
		"(> requested end)",
	)
}
