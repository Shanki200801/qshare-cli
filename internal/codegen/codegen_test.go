package codegen

import (
	"strings"
	"testing"
)

func TestWordsUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, w := range words {
		if w == "" || seen[w] || strings.ContainsAny(w, "- ") {
			t.Fatalf("bad or duplicate word %q", w)
		}
		seen[w] = true
	}
}

func TestGenerateAndParse(t *testing.T) {
	for i := 0; i < 1000; i++ {
		code, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		if parts := strings.Split(code, "-"); len(parts) != 1+PasswordWords {
			t.Fatalf("bad code %q", code)
		}
		if _, err := Nameplate(" " + strings.ToUpper(code) + " "); err != nil {
			t.Fatalf("%q: %v", code, err)
		}
	}
	for _, bad := range []string{"", "abc", "0-a-b-c", "1000-a-b-c", "x-a-b"} {
		if _, err := Nameplate(bad); err == nil {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}
