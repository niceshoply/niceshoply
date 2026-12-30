// Package ids 生成 UUIDv7（RFC 9562）主键，时间有序。
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	mu      sync.Mutex
	lastMs  int64
	lastSeq uint16
	uuidRe  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	NilUUID = "00000000-0000-0000-0000-000000000000"
	nowFunc = time.Now
)

// New 生成 UUIDv7。同毫秒内使用 12 位递增序列保证单调性。
func New() string {
	mu.Lock()
	defer mu.Unlock()
	ms := nowFunc().UnixMilli()
	var seq uint16
	if ms == lastMs {
		lastSeq++
		seq = lastSeq & 0x0fff
	} else {
		lastMs = ms
		var b [2]byte
		_, _ = rand.Read(b[:])
		lastSeq = uint16(b[0])<<8 | uint16(b[1])
		lastSeq &= 0x0fff
		seq = lastSeq
	}
	var u [16]byte
	u[0] = byte(ms >> 40)
	u[1] = byte(ms >> 32)
	u[2] = byte(ms >> 24)
	u[3] = byte(ms >> 16)
	u[4] = byte(ms >> 8)
	u[5] = byte(ms)
	u[6] = 0x70 | byte((seq>>8)&0x0f)
	u[7] = byte(seq & 0xff)
	_, _ = rand.Read(u[8:])
	u[8] = (u[8] & 0x3f) | 0x80
	return format(u)
}

func format(u [16]byte) string {
	var buf [36]byte
	hex.Encode(buf[0:8], u[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], u[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], u[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], u[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], u[10:16])
	return string(buf[:])
}

// Valid 判断是否为合法 UUID 文本（小写或大写均接受）。
func Valid(s string) bool {
	return uuidRe.MatchString(strings.ToLower(s))
}

// Normalize 返回小写 UUID 文本；非法时返回空串。
func Normalize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !uuidRe.MatchString(s) {
		return ""
	}
	return s
}

// RandomToken 生成 n 字节随机数的十六进制串（用于不透明 token）。
func RandomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
