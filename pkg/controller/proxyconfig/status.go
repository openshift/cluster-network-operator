package proxyconfig

import (
	"context"
	"fmt"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/cluster-network-operator/pkg/util/proxyconfig"

	corev1 "k8s.io/api/core/v1"
)

// computeNoProxy returns the noProxy value that should be published for the
// given Proxy, merging user-supplied entries with platform-required ones.
func computeNoProxy(proxy *configv1.Proxy, infra *configv1.Infrastructure, network *configv1.Network, cluster *corev1.ConfigMap) (string, error) {
	if !isSpecNoProxySet(&proxy.Spec) && !isSpecHTTPProxySet(&proxy.Spec) && !isSpecHTTPSProxySet(&proxy.Spec) {
		return "", nil
	}
	if proxy.Spec.NoProxy == noProxyWildcard {
		return proxy.Spec.NoProxy, nil
	}
	noProxy, err := proxyconfig.MergeUserSystemNoProxy(proxy, infra, network, cluster)
	if err != nil {
		return "", fmt.Errorf("failed to merge user/system noProxy settings: %w", err)
	}
	return noProxy, nil
}

// syncProxyStatus computes the current status of proxy and
// updates status of any changes since last sync.
// credentialsSecretName is the managed Secret name to publish in status
// (names.ProxyCredentialsSecretName in Secret mode, empty in inline mode).
// Spec URLs are copied to status unchanged, including any inline userinfo.
func (r *ReconcileProxyConfig) syncProxyStatus(ctx context.Context, proxy *configv1.Proxy, noProxy, credentialsSecretName string) error {
	updated := proxy.DeepCopy()

	updated.Status.HTTPProxy = proxy.Spec.HTTPProxy
	updated.Status.HTTPSProxy = proxy.Spec.HTTPSProxy
	updated.Status.NoProxy = noProxy
	updated.Status.CredentialsSecret.Name = credentialsSecretName

	if !proxyStatusesEqual(proxy.Status, updated.Status) {
		if err := r.client.Status().Update(ctx, updated); err != nil {
			return fmt.Errorf("failed to update proxy status: %w", err)
		}
	}

	return nil
}

// proxyStatusesEqual compares two ProxyStatus values. Returns true if the
// provided values should be considered equal for the purpose of determining
// whether an update is necessary, false otherwise.
func proxyStatusesEqual(a, b configv1.ProxyStatus) bool {
	if a.HTTPProxy != b.HTTPProxy || a.HTTPSProxy != b.HTTPSProxy || a.NoProxy != b.NoProxy {
		return false
	}
	if a.CredentialsSecret.Name != b.CredentialsSecret.Name {
		return false
	}

	return true
}
