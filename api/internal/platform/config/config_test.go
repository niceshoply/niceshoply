// spec: UC-MEDIA-005
package config

import (
	"strings"
	"testing"
)

// TestConfigValidateS3Config：S3 半配置（仅 S3Endpoint 或仅 S3Bucket）返回明确错误；
// 两者都空=禁用、都非空=启用，均不报错（DEBT-M2-014）。
func TestConfigValidateS3Config(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"both empty disables s3", Config{}, false},
		{"both empty with media root", Config{MediaRoot: "./data/media"}, false},
		{"endpoint and bucket set enables s3", Config{S3Endpoint: "http://127.0.0.1:59000", S3Bucket: "niceshoply-test"}, false},
		{"endpoint only", Config{S3Endpoint: "http://127.0.0.1:59000"}, true},
		{"bucket only", Config{S3Bucket: "niceshoply-test"}, true},
		{"whitespace endpoint with bucket", Config{S3Endpoint: "   ", S3Bucket: "niceshoply-test"}, true},
		{"endpoint with whitespace bucket", Config{S3Endpoint: "http://127.0.0.1:59000", S3Bucket: "  "}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Validate() = nil, want error")
				}
				msg := err.Error()
				if !strings.Contains(msg, "S3_ENDPOINT") || !strings.Contains(msg, "S3_BUCKET") {
					t.Fatalf("Validate() error %q 应明确指出 S3_ENDPOINT 与 S3_BUCKET", msg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestLoadS3HalfConfigFailsValidate：通过环境变量只配置 S3_ENDPOINT 或只配置 S3_BUCKET 时，
// Load() 读到的配置经 Validate() 报错；两者同时配置或同时为空时通过。
func TestLoadS3HalfConfigFailsValidate(t *testing.T) {
	t.Setenv("S3_ENDPOINT", "http://127.0.0.1:59000")
	t.Setenv("S3_BUCKET", "")
	if err := Load().Validate(); err == nil {
		t.Fatal("仅设置 S3_ENDPOINT 时 Validate() 应返回错误")
	}

	t.Setenv("S3_ENDPOINT", "")
	t.Setenv("S3_BUCKET", "niceshoply-test")
	if err := Load().Validate(); err == nil {
		t.Fatal("仅设置 S3_BUCKET 时 Validate() 应返回错误")
	}

	t.Setenv("S3_ENDPOINT", "")
	t.Setenv("S3_BUCKET", "")
	if err := Load().Validate(); err != nil {
		t.Fatalf("S3 未配置（均空）时 Validate() = %v, want nil", err)
	}

	t.Setenv("S3_ENDPOINT", "http://127.0.0.1:59000")
	t.Setenv("S3_BUCKET", "niceshoply-test")
	if err := Load().Validate(); err != nil {
		t.Fatalf("S3 完整配置时 Validate() = %v, want nil", err)
	}
}
