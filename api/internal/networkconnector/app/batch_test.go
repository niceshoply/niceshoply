package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"niceshoply/api/internal/networkconnector/domain"
)

func TestPackFeedItemsRespectsMaxBatch(t *testing.T) {
	items := make([]domain.FeedItem, 0, 5)
	for i := 0; i < 5; i++ {
		items = append(items, domain.FeedItem{ItemID: "id-" + string(rune('a'+i)), NodeProductID: "p"})
	}
	batches := packFeedItems(items, 2)
	if len(batches) != 3 || len(batches[0]) != 2 || len(batches[1]) != 2 || len(batches[2]) != 1 {
		t.Fatalf("unexpected packing sizes: %d", len(batches))
	}
	if batches[0][0].ItemID != "id-a" || batches[2][0].ItemID != "id-e" {
		t.Fatalf("order changed: %+v", batches)
	}
	// 上限 500 强制收敛，非法值回落默认。
	if n := clampBatchLimit(999, 500, 500); n != 500 {
		t.Fatalf("clampBatchLimit(999) = %d", n)
	}
	if n := clampBatchLimit(0, 500, 500); n != 500 {
		t.Fatalf("clampBatchLimit(0) = %d", n)
	}
	if got := packFeedItems(nil, 500); got != nil {
		t.Fatalf("empty items should produce no batches, got %v", got)
	}
	big := make([]domain.FeedItem, 501)
	bs := packFeedItems(big, 999)
	if len(bs) != 2 || len(bs[0]) != 500 || len(bs[1]) != 1 {
		t.Fatalf("501 items should pack into 500+1, got %d batches", len(bs))
	}
}

func TestPackEventItemsRespectsMaxEvent(t *testing.T) {
	events := make([]domain.EventItem, 3)
	for i := range events {
		events[i] = domain.EventItem{EventID: "e", Type: domain.EventTypeProductChanged, OccurredAt: "2027-01-01T00:00:00Z", Payload: json.RawMessage(`{}`)}
	}
	batches := packEventItems(events, 2)
	if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
		t.Fatalf("unexpected event packing: %d", len(batches))
	}
	if got := packEventItems(events, 0); len(got) != 1 || len(got[0]) != 3 {
		t.Fatalf("default max should keep 3 events in one batch: %v", len(got))
	}
}

func TestEncryptDecryptSecretRoundtrip(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	secret := "connector_local_test_secret_do_not_use"
	enc1, err := EncryptSecret(key, []byte(secret))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	enc2, err := EncryptSecret(key, []byte(secret))
	if err != nil {
		t.Fatalf("encrypt second time: %v", err)
	}
	if string(enc1) == string(enc2) {
		t.Fatalf("encryption must use random nonce (ciphertexts identical)")
	}
	if strings.Contains(string(enc1), secret) {
		t.Fatalf("ciphertext must not contain plaintext secret")
	}
	if strings.Contains(string(enc1), "connector_local") {
		t.Fatalf("ciphertext leaks plaintext fragment")
	}
	plain, err := DecryptSecret(key, enc1)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(plain) != secret {
		t.Fatalf("decrypted = %q", plain)
	}
	// 错误主密钥失败。
	wrongKey := []byte("fedcba9876543210fedcba9876543210")
	if _, err := DecryptSecret(wrongKey, enc1); err == nil {
		t.Fatalf("decrypt with wrong key should fail")
	}
	// 密文篡改失败。
	tampered := append([]byte(nil), enc1...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := DecryptSecret(key, tampered); err == nil {
		t.Fatalf("decrypt tampered ciphertext should fail")
	}
	// 非 32 字节主密钥拒绝。
	if ValidSecretKey([]byte("short")) {
		t.Fatalf("short key must be invalid")
	}
	if _, err := EncryptSecret([]byte("short"), []byte("secret")); err == nil {
		t.Fatalf("encrypt with invalid key should fail")
	}
}

func TestBackoffAndSnapshotHelpers(t *testing.T) {
	fixed := time.Date(2027, 1, 1, 0, 0, 15, 0, time.UTC)
	// 默认参数与整数倍指数退避由 domain 单测覆盖；此处确认 app 默认值解析。
	s := &Service{}
	if s.maxAttempts() != 8 || s.backoffBase() != 5*time.Second || s.backoffMax() != 5*time.Minute {
		t.Fatalf("unexpected defaults: attempts=%d base=%v max=%v", s.maxAttempts(), s.backoffBase(), s.backoffMax())
	}
	if s.batchSize() != 500 || s.eventMaxItems() != 500 {
		t.Fatalf("unexpected batch defaults: %d/%d", s.batchSize(), s.eventMaxItems())
	}
	s.Now = func() time.Time { return fixed }
	if got := s.now(); !got.Equal(fixed) {
		t.Fatalf("now = %v", got)
	}
	if n := clampBatchLimit(1, 500, 500); n != 1 {
		t.Fatalf("explicit batch size 1 should be kept, got %d", n)
	}
}
