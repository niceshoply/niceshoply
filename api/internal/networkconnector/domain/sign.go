package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strconv"
	"time"
)

// Connector v1 签名头与重放窗口。
const (
	NodeIDHeader    = "X-Nodeshop-Node-Id"
	TimestampHeader = "X-Nodeshop-Timestamp"
	SignatureHeader = "X-Nodeshop-Signature"

	SignaturePrefix    = "v1="
	ReplayWindow       = 300 * time.Second
	DefaultMaxBatch    = 500
	DefaultMaxEvent    = 500
	MinHeartbeatSecond = 10
	MaxHeartbeatSecond = 3600
)

var (
	// ErrInvalidSignature 签名缺失/格式错误/不匹配。
	ErrInvalidSignature = errors.New("connector signature mismatch")
	// ErrTimestampOutOfWindow 时间戳超出 ±300 秒重放窗口。
	ErrTimestampOutOfWindow = errors.New("connector timestamp out of window")
)

// Sign 计算 Connector v1 签名头值：v1=hex(HMAC-SHA256(secret, "{timestamp}." + raw_body))。
// rawBody 必须是实际发送的原始字节（禁止反序列化后重新序列化）。
func Sign(secret string, timestamp int64, rawBody []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(rawBody)
	return SignaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

// Verify 校验签名与重放窗口（±300 秒，或调用方传入的 window）。
// 先校验时间戳窗口，再常量时间比较签名。
func Verify(secret string, timestamp int64, rawBody []byte, signature string, now time.Time, window time.Duration) error {
	if window <= 0 {
		window = ReplayWindow
	}
	diff := now.Unix() - timestamp
	if diff < 0 {
		diff = -diff
	}
	if diff > int64(window/time.Second) {
		return ErrTimestampOutOfWindow
	}
	expected := Sign(secret, timestamp, rawBody)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(signature)) != 1 {
		return ErrInvalidSignature
	}
	return nil
}
