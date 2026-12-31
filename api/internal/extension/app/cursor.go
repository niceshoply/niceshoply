package app

import (
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"niceshoply/api/internal/platform/ids"
)

// encodeTimeCursor 生成 (time, id) 复合游标。
func encodeTimeCursor(t time.Time, id string) string {
	raw := t.UTC().Format(time.RFC3339Nano) + "|" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeTimeCursor 解析 (time, id) 复合游标。
func decodeTimeCursor(cursor string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", err
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 2 {
		return time.Time{}, "", errors.New("malformed cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", err
	}
	if !ids.Valid(parts[1]) {
		return time.Time{}, "", errors.New("malformed cursor id")
	}
	return t, strings.ToLower(parts[1]), nil
}

// encodeStringCursor 生成字符串键游标。
func encodeStringCursor(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

// decodeStringCursor 解析字符串键游标。
func decodeStringCursor(cursor string) (string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", err
	}
	if len(b) == 0 {
		return "", errors.New("malformed cursor")
	}
	return string(b), nil
}

// escapeLike 转义 LIKE 模式中的通配符（配合 ESCAPE '\' 使用）。
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}
