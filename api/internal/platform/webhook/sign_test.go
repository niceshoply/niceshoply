// spec: UC-PAY-003
package webhook

import (
	"testing"
	"time"
)

func TestSignatureVerifiesAndRejectsTampered(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"payment.succeeded"}`)
	ts := int64(1700000000)
	now := time.Unix(ts, 0)
	sig := Sign(secret, ts, body)
	if len(sig) < 6 || sig[:3] != "v1=" {
		t.Fatalf("unexpected signature format: %q", sig)
	}
	if !Verify(secret, ts, body, sig, now) {
		t.Fatal("valid signature rejected")
	}
	if Verify(secret, ts, []byte(`{"event":"payment.succeeded","x":1}`), sig, now) {
		t.Fatal("tampered body accepted")
	}
	if Verify("other-secret", ts, body, sig, now) {
		t.Fatal("wrong secret accepted")
	}
	if Verify(secret, ts, body, "v1=deadbeef", now) {
		t.Fatal("forged signature accepted")
	}
}

func TestSignatureRejectsOutsideWindow(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{}`)
	ts := int64(1700000000)
	sig := Sign(secret, ts, body)
	if Verify(secret, ts, body, sig, time.Unix(ts+MaxSkewSeconds, 0)) != true {
		t.Fatal("boundary skew (+300s) should be accepted")
	}
	if Verify(secret, ts, body, sig, time.Unix(ts+MaxSkewSeconds+1, 0)) {
		t.Fatal("stale timestamp beyond window accepted")
	}
	if Verify(secret, ts, body, sig, time.Unix(ts-MaxSkewSeconds-1, 0)) {
		t.Fatal("future timestamp beyond window accepted")
	}
}

func TestSignatureSupportsRotationList(t *testing.T) {
	secret := "new-secret"
	body := []byte(`{"a":1}`)
	ts := int64(1700000000)
	now := time.Unix(ts, 0)
	old := Sign("old-secret", ts, body)
	cur := Sign(secret, ts, body)
	if !Verify(secret, ts, body, old+","+cur, now) {
		t.Fatal("multi-signature header should verify when any signature matches")
	}
	if Verify(secret, ts, body, "v1=00,"+old, now) {
		t.Fatal("header without matching signature accepted")
	}
}
