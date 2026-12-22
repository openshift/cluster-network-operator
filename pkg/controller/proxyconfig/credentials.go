package proxyconfig

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/cluster-network-operator/pkg/names"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
)

// resolvedProxy holds the proxy URLs that readiness probes (and later the
// managed Secret) should use. In Secret mode, any inline userinfo from the
// spec is replaced by the Secret credentials.
type resolvedProxy struct {
	httpProxy  string
	httpsProxy string
	secretMode bool
}

// proxyCredentialsError is returned when Proxy.spec.credentialsSecret
// validation fails. Callers map it to the ProxyCredentialsInvalid degraded reason.
type proxyCredentialsError struct {
	secretName string
	check      string
}

func (e *proxyCredentialsError) Error() string {
	return fmt.Sprintf("secret %s/%s: %s", names.ProxyCredentialsSourceNamespace, e.secretName, e.check)
}

func newProxyCredentialsError(secretName, check string) error {
	return &proxyCredentialsError{secretName: secretName, check: check}
}

func isProxyCredentialsError(err error) bool {
	_, ok := err.(*proxyCredentialsError)
	return ok
}

// isSpecCredentialsSecretSet returns true if spec.credentialsSecret.name is set.
func isSpecCredentialsSecretSet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.CredentialsSecret.Name) > 0
}

// resolveProxyCredentials validates the optional credentials Secret and returns
// proxy URLs with Secret credentials applied (Secret takes precedence over any
// inline userinfo). When credentialsSecret is unset, the spec URLs are returned
// unchanged.
func (r *ReconcileProxyConfig) resolveProxyCredentials(ctx context.Context, proxyConfig *configv1.ProxySpec) (*resolvedProxy, error) {
	resolved := &resolvedProxy{
		httpProxy:  proxyConfig.HTTPProxy,
		httpsProxy: proxyConfig.HTTPSProxy,
	}
	if !isSpecCredentialsSecretSet(proxyConfig) {
		return resolved, nil
	}

	secretName := proxyConfig.CredentialsSecret.Name
	resolved.secretMode = true

	secret := &corev1.Secret{}
	err := r.client.Get(ctx, types.NamespacedName{
		Namespace: names.ProxyCredentialsSourceNamespace,
		Name:      secretName,
	}, secret)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, newProxyCredentialsError(secretName, "not found")
		}
		return nil, newProxyCredentialsError(secretName, fmt.Sprintf("failed to get: %v", err))
	}

	username, err := secretStringKey(secret, names.ProxyCredentialsSourceUsernameKey)
	if err != nil {
		return nil, newProxyCredentialsError(secretName, err.Error())
	}
	password, err := secretStringKey(secret, names.ProxyCredentialsSourcePasswordKey)
	if err != nil {
		return nil, newProxyCredentialsError(secretName, err.Error())
	}

	if strings.Contains(username, ":") {
		return nil, newProxyCredentialsError(secretName, "username must not contain ':' (RFC 7617)")
	}
	if containsForbiddenCredentialChars(username) {
		return nil, newProxyCredentialsError(secretName, "username contains forbidden control characters")
	}
	if containsForbiddenCredentialChars(password) {
		return nil, newProxyCredentialsError(secretName, "password contains forbidden control characters")
	}

	if isSpecHTTPProxySet(proxyConfig) {
		resolved.httpProxy, err = applyProxyCredentials(proxyConfig.HTTPProxy, username, password)
		if err != nil {
			return nil, newProxyCredentialsError(secretName, fmt.Sprintf("invalid httpProxy URI: %v", err))
		}
	}
	if isSpecHTTPSProxySet(proxyConfig) {
		resolved.httpsProxy, err = applyProxyCredentials(proxyConfig.HTTPSProxy, username, password)
		if err != nil {
			return nil, newProxyCredentialsError(secretName, fmt.Sprintf("invalid httpsProxy URI: %v", err))
		}
	}

	return resolved, nil
}

func secretStringKey(secret *corev1.Secret, key string) (string, error) {
	raw, ok := secret.Data[key]
	if !ok {
		return "", fmt.Errorf("missing key %q", key)
	}
	value := string(raw)
	if len(value) == 0 {
		return "", fmt.Errorf("key %q is empty", key)
	}
	return value, nil
}

func containsForbiddenCredentialChars(s string) bool {
	for _, r := range s {
		if r == 0 || r == '\n' || r == '\r' || unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// applyProxyCredentials parses rawURL and overwrites its userinfo with the
// provided credentials. Go percent-encodes the userinfo when formatting.
func applyProxyCredentials(rawURL, username, password string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	u.User = url.UserPassword(username, password)
	return u.String(), nil
}
