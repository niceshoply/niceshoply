// Package webhook 实现 NiceShoply Webhook 签名 v1（HMAC-SHA256，signed_payload = "{timestamp}.{raw_body}"）。
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// MaxSkewSeconds 防重放窗口（秒）。
const MaxSkewSeconds = 300

// Sign 计算签名：v1=<hex(HMAC-SHA256(secret, "{ts}." + body))>。
func Sign(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify 校验签名与时间戳（常量时间比较、±300 秒重放窗口）。
func Verify(secret string, timestamp int64, body []byte, signature string, now time.Time) bool {
	skew := now.Unix() - timestamp
	if skew < 0 {
		skew = -skew
	}
	if skew > MaxSkewSeconds {
		return false
	}
	expected := Sign(secret, timestamp, body)
	// 支持逗号分隔的多签名（密钥轮换）
	for _, part := range strings.Split(signature, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if hmac.Equal([]byte(expected), []byte(part)) {
			return true
		}
	}
	return false
}
