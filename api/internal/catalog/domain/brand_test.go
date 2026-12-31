// spec: UC-BRAND-001, UC-BRAND-003
package domain

import (
	"errors"
	"strings"
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func TestBrandHandleNameStatusValidation(t *testing.T) {
	cases := []struct {
		handle string
		ok     bool
	}{
		{"acme", true},
		{"acme-tools-2", true},
		{"Acme", false},
		{"-acme", false},
		{"acme_1", false},
		{"", false},
		{strings.Repeat("a", 121), false},
		{strings.Repeat("a", 120), true},
	}
	for _, c := range cases {
		if got := ValidHandle(c.handle); got != c.ok {
			t.Errorf("ValidHandle(%q) = %v, want %v", c.handle, got, c.ok)
		}
	}
	if !ValidBrandName("Acme") || !ValidBrandName("  层库  ") {
		t.Fatal("expected valid brand names")
	}
	if ValidBrandName("") || ValidBrandName("   ") || ValidBrandName(strings.Repeat("品", 121)) {
		t.Fatal("expected invalid brand names")
	}
	if !ValidBrandStatus(BrandStatusActive) || !ValidBrandStatus(BrandStatusHidden) {
		t.Fatal("expected active/hidden to be valid")
	}
	if ValidBrandStatus("") || ValidBrandStatus("deleted") {
		t.Fatal("expected other status values to be invalid")
	}
}

func TestBrandHandleConflictMapping(t *testing.T) {
	err := BrandHandleConflict("acme")
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		t.Fatalf("expected *apperr.Error, got %T", err)
	}
	if ae.Code != apperr.CodeConflictDuplicate {
		t.Fatalf("code = %q, want %q", ae.Code, apperr.CodeConflictDuplicate)
	}
	if ae.Status != 409 {
		t.Fatalf("status = %d, want 409", ae.Status)
	}
	if len(ae.Details) == 0 || ae.Details[0].Field != "handle" {
		t.Fatalf("expected handle detail, got %+v", ae.Details)
	}
}
