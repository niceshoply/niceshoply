package ids

import (
	"strings"
	"testing"
)

func TestUUIDv7ValidAndOrdered(t *testing.T) {
	a := New()
	if !Valid(a) || len(a) != 36 || a[14] != '7' {
		t.Fatalf("not a UUIDv7: %q", a)
	}
	b := New()
	if a == b {
		t.Fatal("duplicate UUIDv7 generated")
	}
	if a >= b {
		t.Fatalf("UUIDv7 not time-ordered: %s >= %s", a, b)
	}
	if Normalize(strings.ToUpper(a)) != a || Normalize("not-a-uuid") != "" || Normalize("  "+a+" ") != a {
		t.Fatal("normalize wrong")
	}
	if Valid("") || Valid("00000000-0000-0000-0000-00000000000g") {
		t.Fatal("invalid uuid accepted")
	}
	tok := RandomToken(24)
	if len(tok) < 32 || tok == RandomToken(24) {
		t.Fatalf("random token not unique/strong: %q", tok)
	}
}
