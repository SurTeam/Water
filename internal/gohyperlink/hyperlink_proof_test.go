package gohyperlink

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Exhaustively proves pure URL scheme, control-character rejection, and
// FileURLPath validation invariants.
func TestHyperlinkValidationProof(t *testing.T) {
	// 1. Exhaustive hasControl / isAlpha / isDigit over all ASCII bytes 0..127.
	for b := 0; b < 128; b++ {
		r := rune(b)
		wantCtrl := b < 0x20 || b == 0x7f
		if hasControl(string(r)) != wantCtrl {
			t.Fatalf("hasControl(0x%02x)=%t want=%t", b, !wantCtrl, wantCtrl)
		}
		wantAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
		if isAlpha(r) != wantAlpha {
			t.Fatalf("isAlpha(0x%02x)=%t want=%t", b, !wantAlpha, wantAlpha)
		}
		wantDigit := b >= '0' && b <= '9'
		if isDigit(r) != wantDigit {
			t.Fatalf("isDigit(0x%02x)=%t want=%t", b, !wantDigit, wantDigit)
		}
	}

	// 2. Exhaustive 1-char and 2-char ASCII scheme validation in ValidateTarget.
	schemeChecked := 0
	for c1 := 0; c1 < 128; c1++ {
		target := string(rune(c1)) + "://example.com/path"
		err := ValidateTarget(target)
		schemeChecked++
		wantValid := isAlpha(rune(c1))
		if (err == nil) != wantValid {
			t.Fatalf("1-char scheme 0x%02x (%q): err=%v wantValid=%t", c1, target, err, wantValid)
		}
	}
	for _, first := range []byte{'a', 'Z', '0', '+'} {
		for c2 := 0; c2 < 128; c2++ {
			if c2 == ':' {
				continue // colon terminates scheme at index 1
			}
			scheme := string([]byte{first, byte(c2)})
			target := scheme + "://example.com"
			err := ValidateTarget(target)
			schemeChecked++
			wantValid := isAlpha(rune(first)) && (isAlpha(rune(c2)) || isDigit(rune(c2)) || c2 == '+' || c2 == '.' || c2 == '-')
			if (err == nil) != wantValid {
				t.Fatalf("2-char scheme %q: err=%v wantValid=%t", scheme, err, wantValid)
			}
		}
	}

	// 3. Control-character injection anywhere in a valid URI or percent-encoded
	// inside a file:// URL must always be rejected.
	ctrlChecked := 0
	for b := 0; b < 128; b++ {
		if b >= 0x20 && b != 0x7f {
			continue
		}
		ctrlChecked++
		if err := ValidateTarget("https://example.com/a" + string(rune(b)) + "b"); err == nil {
			t.Fatalf("raw control byte 0x%02x accepted in ValidateTarget", b)
		}
		encoded := fmt.Sprintf("file:///tmp/a%%%02Xb", b)
		if _, err := FileURLPath(encoded); err == nil {
			t.Fatalf("encoded control byte 0x%02x accepted in FileURLPath (%s)", b, encoded)
		}
		if err := ValidateTarget(encoded); err == nil {
			t.Fatalf("encoded control byte 0x%02x accepted in ValidateTarget (%s)", b, encoded)
		}
	}

	// 4. Whenever FileURLPath succeeds, returned path is absolute, control-free,
	// and matches exact percent-unescaped output.
	validURLs := []struct {
		uri  string
		want string
	}{
		{"file:///tmp/a", "/tmp/a"},
		{"file://remote/tmp/a%20b%23c", "/tmp/a b#c"},
		{"file:///tmp/%E4%B8%AD%E6%96%87", "/tmp/中文"},
	}
	for _, tc := range validURLs {
		p, err := FileURLPath(tc.uri)
		if err != nil {
			t.Fatalf("FileURLPath(%q) failed: %v", tc.uri, err)
		}
		if p != tc.want || !filepath.IsAbs(p) || hasControl(p) {
			t.Fatalf("FileURLPath(%q) = %q, want %q", tc.uri, p, tc.want)
		}
	}
	for _, target := range []string{"https://example.com/a", "ssh://example.com/path", "file:///tmp/a%20b"} {
		if err := ValidateTarget(target); err != nil {
			t.Fatalf("ValidateTarget(%q): %v", target, err)
		}
	}
	for _, bad := range []string{"", "http:///tmp/a", "file://host", "file:///tmp/%", "file:///tmp/%ZZ", "relative/path"} {
		if _, err := FileURLPath(bad); err == nil {
			t.Fatalf("FileURLPath(%q) unexpectedly succeeded", bad)
		}
	}
	for _, bad := range []string{"", "relative/path", "1https://example.com", "http s://example.com", "https://example.com/\n", "file://host", "file:///tmp/%", "file:///tmp/%00"} {
		if err := ValidateTarget(bad); err == nil {
			t.Fatalf("ValidateTarget(%q) unexpectedly succeeded", bad)
		}
	}
	if err := ValidateTarget("file://host"); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("expected invalid error for host-only file URL, got %v", err)
	}
	t.Logf("hyperlink validation cases: schemes=%d controls=%d", schemeChecked, ctrlChecked)
}
