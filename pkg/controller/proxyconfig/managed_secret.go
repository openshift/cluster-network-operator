package proxyconfig

import (
	"bytes"
	"context"
	"fmt"

	"github.com/openshift/cluster-network-operator/pkg/names"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// syncManagedProxyCredentialsSecret creates or updates the managed
// openshift-config-managed/proxy-credentials Secret when its data differs.
// No-op writes are avoided so consumers are not rolled out spuriously.
func (r *ReconcileProxyConfig) syncManagedProxyCredentialsSecret(ctx context.Context, resolved *resolvedProxy, noProxy string) error {
	desired := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      names.ProxyCredentialsSecretName,
			Namespace: names.ProxyCredentialsSecretNamespace,
			Annotations: map[string]string{
				names.OpenShiftComponent: names.ClusterNetworkOperatorJiraComponent,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			names.ProxyCredentialsManagedHTTPProxyKey:  []byte(resolved.httpProxy),
			names.ProxyCredentialsManagedHTTPSProxyKey: []byte(resolved.httpsProxy),
			names.ProxyCredentialsManagedNoProxyKey:    []byte(noProxy),
		},
	}

	current := &corev1.Secret{}
	err := r.client.Get(ctx, names.ProxyCredentialsSecret(), current)
	if apierrors.IsNotFound(err) {
		if err := r.client.Create(ctx, desired); err != nil {
			return fmt.Errorf("failed to create managed proxy credentials secret: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to get managed proxy credentials secret: %w", err)
	}

	if proxyCredentialsSecretsEqual(current, desired) {
		return nil
	}

	current.Type = desired.Type
	current.Data = desired.Data
	if current.Annotations == nil {
		current.Annotations = map[string]string{}
	}
	current.Annotations[names.OpenShiftComponent] = names.ClusterNetworkOperatorJiraComponent
	if err := r.client.Update(ctx, current); err != nil {
		return fmt.Errorf("failed to update managed proxy credentials secret: %w", err)
	}
	return nil
}

// deleteManagedProxyCredentialsSecret deletes the managed Secret if it exists.
func (r *ReconcileProxyConfig) deleteManagedProxyCredentialsSecret(ctx context.Context) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      names.ProxyCredentialsSecretName,
			Namespace: names.ProxyCredentialsSecretNamespace,
		},
	}
	if err := r.client.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete managed proxy credentials secret: %w", err)
	}
	return nil
}

func proxyCredentialsSecretsEqual(a, b *corev1.Secret) bool {
	if a.Annotations[names.OpenShiftComponent] != b.Annotations[names.OpenShiftComponent] {
		return false
	}
	keys := []string{
		names.ProxyCredentialsManagedHTTPProxyKey,
		names.ProxyCredentialsManagedHTTPSProxyKey,
		names.ProxyCredentialsManagedNoProxyKey,
	}
	for _, key := range keys {
		if !bytes.Equal(a.Data[key], b.Data[key]) {
			return false
		}
	}
	return true
}
