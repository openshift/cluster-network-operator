package proxyconfig

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/cluster-network-operator/pkg/names"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestResolveProxyCredentialsValidation(t *testing.T) {
	tests := []struct {
		name       string
		spec       configv1.ProxySpec
		secret     *corev1.Secret
		wantErr    string
		wantSecret bool
	}{
		{
			name: "secret missing",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			wantErr: "not found",
		},
		{
			name: "missing username key",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:  credentialsSecret("proxy-creds", map[string][]byte{"password": []byte("p")}),
			wantErr: `missing key "username"`,
		},
		{
			name: "empty password",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:  credentialsSecret("proxy-creds", map[string][]byte{"username": []byte("u"), "password": []byte("")}),
			wantErr: `key "password" is empty`,
		},
		{
			name: "colon in username",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:  credentialsSecret("proxy-creds", map[string][]byte{"username": []byte("u:s"), "password": []byte("p")}),
			wantErr: "username must not contain ':'",
		},
		{
			name: "control character in password",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:  credentialsSecret("proxy-creds", map[string][]byte{"username": []byte("u"), "password": []byte("p\nw")}),
			wantErr: "password contains forbidden control characters",
		},
		{
			name: "credentialsSecret with no URLs",
			spec: configv1.ProxySpec{
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:  credentialsSecret("proxy-creds", map[string][]byte{"username": []byte("u"), "password": []byte("p")}),
			wantErr: "httpProxy or httpsProxy must be set",
		},
		{
			name: "inline userinfo accepted; secret wins",
			spec: configv1.ProxySpec{
				HTTPProxy:         "http://inline:inlinepass@proxy.example.com:3128",
				HTTPSProxy:        "http://inline:inlinepass@proxy.example.com:3128",
				CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
			},
			secret:     credentialsSecret("proxy-creds", map[string][]byte{"username": []byte("secretuser"), "password": []byte("secretpass")}),
			wantSecret: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objs []runtime.Object
			if tt.secret != nil {
				objs = append(objs, tt.secret)
			}
			r := &ReconcileProxyConfig{client: fake.NewClientBuilder().WithRuntimeObjects(objs...).Build()}

			if tt.wantErr == "httpProxy or httpsProxy must be set" {
				err := r.ValidateProxyConfig(context.Background(), &tt.spec)
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ValidateProxyConfig() error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}

			resolved, err := r.resolveProxyCredentials(context.Background(), &tt.spec)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolveProxyCredentials() error = %v, want containing %q", err, tt.wantErr)
				}
				if !isProxyCredentialsError(err) {
					t.Fatalf("expected proxyCredentialsError, got %T", err)
				}
				if strings.Contains(err.Error(), "inlinepass") || strings.Contains(err.Error(), "secretpass") {
					t.Fatalf("error leaked credentials: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveProxyCredentials() unexpected error: %v", err)
			}
			if resolved.secretMode != tt.wantSecret {
				t.Fatalf("secretMode = %v, want %v", resolved.secretMode, tt.wantSecret)
			}
			if tt.wantSecret {
				u, err := url.Parse(resolved.httpProxy)
				if err != nil {
					t.Fatalf("parse resolved httpProxy: %v", err)
				}
				if u.User.Username() != "secretuser" {
					t.Fatalf("username = %q, want secretuser", u.User.Username())
				}
				pass, _ := u.User.Password()
				if pass != "secretpass" {
					t.Fatalf("password = %q, want secretpass", pass)
				}
				if strings.Contains(resolved.httpProxy, "inlinepass") {
					t.Fatalf("resolved URL retained inline credentials: %s", redactProxyURL(resolved.httpProxy))
				}
			}
		})
	}
}

func TestApplyProxyCredentialsPercentEncoding(t *testing.T) {
	special := `p@ss: /%$\"'#`
	raw := "http://proxy.example.com:3128/path"
	got, err := applyProxyCredentials(raw, "user name", special)
	if err != nil {
		t.Fatalf("applyProxyCredentials: %v", err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("parse result: %v", err)
	}
	if u.User.Username() != "user name" {
		t.Fatalf("username = %q, want %q", u.User.Username(), "user name")
	}
	pass, ok := u.User.Password()
	if !ok {
		t.Fatal("expected password in userinfo")
	}
	if pass != special {
		t.Fatalf("password round-trip = %q, want %q", pass, special)
	}
}

func TestReadinessProbeUsesSecretCredentials(t *testing.T) {
	secretUser, secretPass := "secretuser", "secretpass"
	inlineUser, inlinePass := "inlineuser", "inlinepass"

	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(endpoint.Close)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Proxy-Authorization")
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(secretUser+":"+secretPass))
		if auth != want {
			w.Header().Set("Proxy-Authenticate", "Basic")
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		// Act as a forward proxy: fetch the absolute-form request URL.
		out, err := http.Get(r.RequestURI)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer out.Body.Close()
		for k, vv := range out.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(out.StatusCode)
		_, _ = io.Copy(w, out.Body)
	}))
	t.Cleanup(proxy.Close)

	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatalf("parse proxy URL: %v", err)
	}
	proxyURL.User = url.UserPassword(inlineUser, inlinePass)

	secret := credentialsSecret("proxy-creds", map[string][]byte{
		"username": []byte(secretUser),
		"password": []byte(secretPass),
	})
	r := &ReconcileProxyConfig{client: fake.NewClientBuilder().WithRuntimeObjects(secret).Build()}

	spec := &configv1.ProxySpec{
		HTTPProxy:          proxyURL.String(),
		CredentialsSecret:  configv1.SecretNameReference{Name: "proxy-creds"},
		ReadinessEndpoints: []string{endpoint.URL},
	}
	if err := r.ValidateProxyConfig(context.Background(), spec); err != nil {
		t.Fatalf("ValidateProxyConfig with Secret credentials failed: %v", err)
	}

	// Probe with only inline credentials (no Secret mode) against a proxy that
	// requires the Secret creds should fail — confirms the previous success
	// used Secret credentials, not inline ones.
	specNoSecret := &configv1.ProxySpec{
		HTTPProxy:          proxyURL.String(),
		ReadinessEndpoints: []string{endpoint.URL},
	}
	if err := r.ValidateProxyConfig(context.Background(), specNoSecret); err == nil {
		t.Fatal("expected probe failure when using inline credentials only")
	}
}

func TestCredentialsSecretOnlyDoesNotSkipValidation(t *testing.T) {
	proxy := proxyWithSpec(configv1.ProxySpec{
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})
	_, reconciler := newProxyConfigReconciler(t, proxy, networkWithClusterCIDR("10.128.0.0/14"), infrastructureWithAPIServer("api-int.example.com"))
	_, err := reconciler.Reconcile(context.Background(), reconcile.Request{NamespacedName: names.Proxy()})
	if err == nil {
		t.Fatal("expected reconcile error when credentialsSecret is set without proxy URLs")
	}
	if !strings.Contains(err.Error(), "httpProxy or httpsProxy must be set") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func credentialsSecret(name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: names.ProxyCredentialsSourceNamespace,
		},
		Data: data,
	}
}
