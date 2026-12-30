package idem

import (
	"strings"
	"testing"

	"niceshoply/api/internal/platform/apperr"
)

func TestValidateKeyAndFingerprint(t *testing.T) {
	if err := ValidateKey(strings.Repeat("k", 16)); err != nil {
		t.Fatalf("16-char key rejected: %v", err)
	}
	if err := ValidateKey(strings.Repeat("k", 255)); err != nil {
		t.Fatalf("255-char key rejected: %v", err)
	}
	for _, bad := range []string{"", "short", strings.Repeat("k", 256), strings.Repeat(" ", 20)} {
		err := ValidateKey(bad)
		if ae := apperr.As(err); ae == nil || (ae.Code != apperr.CodeValidationFailed && ae.Code != apperr.CodeInvalidFormat) {
			t.Fatalf("invalid key %q accepted: %v", bad, err)
		}
	}
	fp := Fingerprint("POST", "/orders", map[string]any{"a": 1, "b": 2})
	if len(fp) != 64 {
		t.Fatalf("unexpected fingerprint length: %d", len(fp))
	}
	// 同输入同指纹；字段顺序不影响（JSON 规范化）
	fp2 := Fingerprint("POST", "/orders", map[string]any{"b": 2, "a": 1})
	if fp != fp2 {
		t.Fatal("fingerprint must be deterministic for equivalent payloads")
	}
	if fp == Fingerprint("POST", "/orders", map[string]any{"a": 1, "b": 3}) {
		t.Fatal("different payload must change fingerprint")
	}
}
