//go:build formal

package frameproof

import (
	"go/ast"
	"strings"
	"testing"
)

// LastIndexByte on the prefix returns -1 or the greatest matching index.
// Every possible such index is quantified independently of the payload.
// On each continuing iteration the concatenation is unchanged and the
// remaining length strictly decreases, so iteration partitions the input.
const pasteInputs = `
(declare-const idx Int)
(declare-const size Int)
(declare-const bound Int)
(declare-const last Int)
(assert (<= 0 size 9223372036854775807))
(assert (<= (- 9223372036854775808) bound 9223372036854775807))
(assert (=> (< 0 bound size) (and (<= (- 1) last) (< last bound))))
(define-fun split () Int
  (ite (or (<= bound 0) (<= size bound)) size
       (ite (= last (- 1)) bound (+ last 1))))
`

func proveChunks(src proofSource, fn, arg string) {
	src.decl["signature"], _, _ = strings.Cut(src.decl[fn], "{")
	src.rule("signature", "func "+fn+"("+arg+" []byte,max int)(chunk,rest []byte)")
	s := sliceState{
		vars:   map[string]symVal{"max": {"bound", kindInt}},
		views:  map[string]sliceView{arg: {0, "0", "size", "size"}},
		memory: map[int]byteMap{0: func(i string) string { return i }},
		path:   "true",
		proof:  &sliceProof{},
	}
	s.execute(src.decl[fn], func(b sliceState, results []ast.Expr) {
		if len(results) != 2 {
			src.t.Fatal("expected a chunk and a remainder")
		}
		b.require(term("=>", term("and", term("<=", "0", "idx"), term("<", "idx", "size")), same(b.memory[0]("idx"), "idx")))
		chunk := b.view(results[0])
		if chunk.store != 0 {
			src.t.Fatal("unmodeled chunk storage")
		}
		b.require(term("and", same(chunk.offset, "0"), same(chunk.length, "split"),
			term("=>", term(">", "size", "0"), term(">", chunk.length, "0")),
			term("=>", term(">", "bound", "0"), term("<=", chunk.length, "bound"))))
		if id, ok := results[1].(*ast.Ident); ok && id.Name == "nil" {
			b.require(same(chunk.length, "size"))
			return
		}
		rest := b.view(results[1])
		if rest.store != 0 {
			src.t.Fatal("unmodeled remainder storage")
		}
		b.require(term("and", same(rest.offset, chunk.length), same(plus(rest.length, chunk.length), "size"),
			term("=>", term(">", "size", "0"), term("<", rest.length, "size"))))
	})
	s.verify(src, fn, pasteInputs,
		"(<= bound 0)",
		"(and (> bound 0) (<= size bound))",
		"(and (< 0 bound size) (>= last 0))",
		"(and (< 0 bound size) (= last (- 1)))",
	)
}

// Paste symbolically proves internal/goui/paste_input.go::nextPasteChunk.
func Paste(t *testing.T) {
	src := readSource(t, "goui", "paste_input", "nextPasteChunk")
	proveChunks(src, "nextPasteChunk", "data")
}

// TuiPaste symbolically proves internal/gotui/app.go::nextInputChunk.
func TuiPaste(t *testing.T) {
	src := readSource(t, "gotui", "app", "nextInputChunk")
	proveChunks(src, "nextInputChunk", "b")
}
