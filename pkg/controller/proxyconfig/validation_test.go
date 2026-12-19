package proxyconfig

import (
	"context"
	"crypto/x509"
	"strings"
	"testing"
)

func TestRedactProxyURL(t *testing.T) {
	tests := []struct {
		name  string
		proxy string
		want  string
	}{
		{
			name:  "redacts password",
			proxy: "http://user:s3cret@proxy.example.com:3128",
			want:  "http://user:xxxxx@proxy.example.com:3128",
		},
		{
			name:  "no userinfo unchanged",
			proxy: "http://proxy.example.com:3128",
			want:  "http://proxy.example.com:3128",
		},
		{
			name:  "at-sign without parseable URL",
			proxy: "not a url but has user:pass@host",
			want:  "<redacted-proxy-url>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := redactProxyURL(tt.proxy)
			if got != tt.want {
				t.Fatalf("redactProxyURL(%q) = %q, want %q", tt.proxy, got, tt.want)
			}
			if strings.Contains(got, "s3cret") {
				t.Fatalf("redacted URL still contains password: %q", got)
			}
		})
	}
}

func TestValidateReadinessEndpointRedactsProxyCredentials(t *testing.T) {
	password := "super-secret-password"
	proxy := "http://alice:" + password + "@127.0.0.1:1"
	err := validateReadinessEndpoint(context.Background(), []*x509.Certificate{}, proxy, "http://example.com/")
	if err == nil {
		t.Fatal("expected probe error against closed port")
	}
	if strings.Contains(err.Error(), password) {
		t.Fatalf("probe error leaked password: %v", err)
	}
	if !strings.Contains(err.Error(), "xxxxx") && !strings.Contains(err.Error(), "alice") {
		// Redacted form keeps the username and replaces the password with xxxxx.
		t.Logf("error message: %v", err)
	}
	if strings.Contains(err.Error(), "alice:"+password) {
		t.Fatalf("probe error contained raw userinfo: %v", err)
	}
}
