package domain

import (
	"testing"
	"time"

	"niceshoply/api/internal/platform/apperr"
)

func TestBackoffExponentialCapped(t *testing.T) {
	base := 5 * time.Second
	max := 5 * time.Minute
	want := []time.Duration{
		5 * time.Second, // attempts=0 → base
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		80 * time.Second,
		160 * time.Second,
		5 * time.Minute, // 320s capped
		5 * time.Minute,
	}
	for attempts, w := range want {
		if got := Backoff(attempts, base, max); got != w {
			t.Fatalf("Backoff(%d) = %v, want %v", attempts, got, w)
		}
	}
	// 极大 attempts 不溢出且收敛到上限。
	if got := Backoff(1000, 5*time.Second, 5*time.Minute); got != 5*time.Minute {
		t.Fatalf("Backoff(1000) = %v, want cap", got)
	}
	// 默认参数。
	if got := Backoff(1, 0, 0); got != 5*time.Second {
		t.Fatalf("Backoff default base = %v", got)
	}
	if got := Backoff(10, 0, 0); got != 5*time.Minute {
		t.Fatalf("Backoff default cap = %v", got)
	}
}

func TestValidateConnectInput(t *testing.T) {
	ok, err := ValidateConnectInput(ConnectInput{
		NetworkBaseURL: "https://network.example.test/",
		BindingCode:    " bind-123 ",
		NodeName:       " My Shop ",
	}, "https://shop.example.test")
	if err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if ok.NetworkBaseURL != "https://network.example.test" || ok.BindingCode != "bind-123" || ok.NodeName != "My Shop" || ok.OfficialDomain != "shop.example.test" {
		t.Fatalf("unexpected normalized input: %+v", ok)
	}

	cases := []struct {
		name  string
		in    ConnectInput
		field string
	}{
		{"http-base-url", ConnectInput{NetworkBaseURL: "http://network.example.test", BindingCode: "b", NodeName: "n", OfficialDomain: "shop.example.test"}, "network_base_url"},
		{"base-url-path", ConnectInput{NetworkBaseURL: "https://network.example.test/api", BindingCode: "b", NodeName: "n", OfficialDomain: "shop.example.test"}, "network_base_url"},
		{"missing-binding", ConnectInput{NetworkBaseURL: "https://network.example.test", NodeName: "n", OfficialDomain: "shop.example.test"}, "binding_code"},
		{"missing-node-name", ConnectInput{NetworkBaseURL: "https://network.example.test", BindingCode: "b", OfficialDomain: "shop.example.test"}, "node_name"},
		{"bad-official-domain", ConnectInput{NetworkBaseURL: "https://network.example.test", BindingCode: "b", NodeName: "n", OfficialDomain: "https://shop.example.test"}, "official_domain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateConnectInput(tc.in, "https://shop.example.test")
			ae := apperr.As(err)
			if ae == nil || ae.Code != apperr.CodeValidationFailed || ae.Status != 400 || len(ae.Details) == 0 || ae.Details[0].Field != tc.field {
				t.Fatalf("err = %#v, want VALIDATION_FAILED field=%s", err, tc.field)
			}
		})
	}

	// official_domain 省略且站点地址无法推导（如 http://localhost:3000）时要求显式提供。
	_, err = ValidateConnectInput(ConnectInput{NetworkBaseURL: "https://network.example.test", BindingCode: "b", NodeName: "n"}, "http://localhost:3000")
	if ae := apperr.As(err); ae == nil || ae.Details[0].Field != "official_domain" {
		t.Fatalf("expected official_domain validation error, got %v", err)
	}
	// 仅 http 站点地址也可推导出合法主机名（部署时建议 https；official_url 的 https 由部署配置保证）。
	derived, err := ValidateConnectInput(ConnectInput{NetworkBaseURL: "https://network.example.test", BindingCode: "b", NodeName: "n"}, "https://shop.example.test:8443")
	if err != nil || derived.OfficialDomain != "shop.example.test" {
		t.Fatalf("derive domain: %+v, %v", derived, err)
	}
	if nodeURL := ValidateNodeURL("https://shop.example.test"); nodeURL != "https://shop.example.test" {
		t.Fatalf("node_url = %q", nodeURL)
	}
	if nodeURL := ValidateNodeURL("http://localhost:3000"); nodeURL != "" {
		t.Fatalf("http node_url should be omitted, got %q", nodeURL)
	}
}
