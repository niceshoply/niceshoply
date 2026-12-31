package domain

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type sigVector struct {
	ID               string `json:"id"`
	Secret           string `json:"secret"`
	Timestamp        int64  `json:"timestamp"`
	BodyFile         string `json:"body_file"`
	Signature        string `json:"signature"`
	VerificationTime *int64 `json:"verification_time"`
	MaxClockSkew     int64  `json:"max_clock_skew_seconds"`
}

func loadVector(t *testing.T, rel string) (sigVector, []byte) {
	t.Helper()
	base := filepath.Join("testdata", "connector-v1")
	raw, err := os.ReadFile(filepath.Join(base, rel))
	if err != nil {
		t.Fatalf("read vector %s: %v", rel, err)
	}
	var v sigVector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("parse vector %s: %v", rel, err)
	}
	// body_file 相对向量文件所在目录解析（负向向量多用 "../connector-heartbeat.body.json" 引用正向向量 body）。
	body, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Join(base, rel)), filepath.FromSlash(v.BodyFile)))
	if err != nil {
		t.Fatalf("read vector body %s: %v", v.BodyFile, err)
	}
	return v, body
}

// 有效向量与共享契约 contracts/connector/v1/signature-vectors 一致（已复制到 testdata，见 SOURCE.md）。
func TestSignMatchesContractSignatureVectors(t *testing.T) {
	names := []string{
		"connector-v1-heartbeat.json",
		"connector-v1-config.json",
		"connector-v1-feed-batch.json",
		"connector-v1-events.json",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			v, body := loadVector(t, name)
			got := Sign(v.Secret, v.Timestamp, body)
			if got != v.Signature {
				t.Fatalf("signature = %s, want %s", got, v.Signature)
			}
			if err := Verify(v.Secret, v.Timestamp, body, got, time.Unix(v.Timestamp, 0), ReplayWindow); err != nil {
				t.Fatalf("verify valid vector: %v", err)
			}
			// 篡改 body 后签名必须不匹配。
			tampered := append([]byte(nil), body...)
			tampered = append(tampered, ' ')
			if err := Verify(v.Secret, v.Timestamp, tampered, got, time.Unix(v.Timestamp, 0), ReplayWindow); !errors.Is(err, ErrInvalidSignature) {
				t.Fatalf("verify tampered body err = %v, want ErrInvalidSignature", err)
			}
		})
	}
}

// 负向向量与共享契约 contracts/connector/v1/signature-vectors/negative 一致。
func TestSignNegativeVectors(t *testing.T) {
	cases := []struct {
		file   string
		now    func(v sigVector) time.Time
		window time.Duration
		want   error
	}{
		{
			file: "negative/connector-v1-negative-tampered-body.json",
			now:  func(v sigVector) time.Time { return time.Unix(v.Timestamp, 0) },
			want: ErrInvalidSignature,
		},
		{
			file: "negative/connector-v1-negative-wrong-secret.json",
			now:  func(v sigVector) time.Time { return time.Unix(v.Timestamp, 0) },
			want: ErrInvalidSignature,
		},
		{
			file: "negative/connector-v1-negative-tampered-timestamp.json",
			now:  func(v sigVector) time.Time { return time.Unix(v.Timestamp, 0) },
			want: ErrInvalidSignature,
		},
		{
			file: "negative/connector-v1-negative-timestamp-out-of-window.json",
			now: func(v sigVector) time.Time {
				if v.VerificationTime != nil {
					return time.Unix(*v.VerificationTime, 0)
				}
				return time.Unix(v.Timestamp, 0)
			},
			want: ErrTimestampOutOfWindow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			v, body := loadVector(t, tc.file)
			window := ReplayWindow
			if v.MaxClockSkew > 0 {
				window = time.Duration(v.MaxClockSkew) * time.Second
			}
			err := Verify(v.Secret, v.Timestamp, body, v.Signature, tc.now(v), window)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Verify err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSignVerifyWindowBoundary(t *testing.T) {
	body := []byte(`{"protocol_version":"v1"}`)
	ts := int64(1798761600)
	sig := Sign("s3cr3t", ts, body)
	if err := Verify("s3cr3t", ts, body, sig, time.Unix(ts+300, 0), ReplayWindow); err != nil {
		t.Fatalf("within window should pass: %v", err)
	}
	if err := Verify("s3cr3t", ts, body, sig, time.Unix(ts+301, 0), ReplayWindow); !errors.Is(err, ErrTimestampOutOfWindow) {
		t.Fatalf("beyond window err = %v, want ErrTimestampOutOfWindow", err)
	}
	if err := Verify("s3cr3t", ts, body, "v1=deadbeef", time.Unix(ts, 0), ReplayWindow); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("bad signature err = %v, want ErrInvalidSignature", err)
	}
}
