package proxyconfig

import (
	"context"
	"fmt"
	"log"

	configv1 "github.com/openshift/api/config/v1"
	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/controller/statusmanager"
	"github.com/openshift/cluster-network-operator/pkg/hypershift"
	"github.com/openshift/cluster-network-operator/pkg/names"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/watch"
	v1coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/cache"

	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

var secretGVR = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}

// Add to the given Manager and start it when the Manager is started.
func Add(mgr manager.Manager, status *statusmanager.StatusManager, c cnoclient.Client, _ featuregates.FeatureGate) error {
	reconciler, err := newReconciler(status, c)
	if err != nil {
		return fmt.Errorf("failed to create reconciler: %w", err)
	}

	return add(mgr, reconciler)
}

// newReconciler returns a new reconcile.Reconciler
func newReconciler(status *statusmanager.StatusManager, c cnoclient.Client) (*ReconcileProxyConfig, error) {
	// Watch just the namespace that contains trusted-ca-bundle
	cmInformer := v1coreinformers.NewConfigMapInformer(
		c.Default().Kubernetes(),
		names.AdditionalTrustBundleConfigMapNamespace,
		0, // don't resync
		cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})

	metaClient, err := metadata.NewForConfig(c.Default().Config())
	if err != nil {
		return nil, fmt.Errorf("failed to create metadata client for proxy credentials watches: %w", err)
	}

	// Metadata-only watch of Secrets in openshift-config. Contents are read with a
	// live Get during reconcile so we do not cache every Secret in that namespace.
	sourceSecretInformer := newSecretMetadataInformer(
		metaClient,
		names.ProxyCredentialsSourceNamespace,
		nil,
	)

	// Metadata-only watch of the managed proxy-credentials Secret (name-filtered)
	// so CNO can repair external deletion or drift.
	managedSecretInformer := newSecretMetadataInformer(
		metaClient,
		names.ProxyCredentialsSecretNamespace,
		func(opts *metav1.ListOptions) {
			opts.FieldSelector = fields.OneTermEqualSelector("metadata.name", names.ProxyCredentialsSecretName).String()
		},
	)

	r := &ReconcileProxyConfig{
		client:                c.Default().CRClient(),
		status:                status,
		cmInformer:            cmInformer,
		sourceSecretInformer:  sourceSecretInformer,
		managedSecretInformer: managedSecretInformer,
	}

	c.Default().AddCustomInformer(cmInformer)
	c.Default().AddCustomInformer(sourceSecretInformer)
	c.Default().AddCustomInformer(managedSecretInformer)

	return r, nil
}

// newSecretMetadataInformer returns a PartialObjectMetadata informer for Secrets
// in the given namespace. tweak may add field selectors; contents are not cached.
func newSecretMetadataInformer(metaClient metadata.Interface, namespace string, tweak func(*metav1.ListOptions)) cache.SharedIndexInformer {
	return cache.NewSharedIndexInformer(
		&cache.ListWatch{
			ListFunc: func(opts metav1.ListOptions) (runtime.Object, error) {
				if tweak != nil {
					tweak(&opts)
				}
				return metaClient.Resource(secretGVR).Namespace(namespace).List(context.TODO(), opts)
			},
			WatchFunc: func(opts metav1.ListOptions) (watch.Interface, error) {
				if tweak != nil {
					tweak(&opts)
				}
				return metaClient.Resource(secretGVR).Namespace(namespace).Watch(context.TODO(), opts)
			},
		},
		&metav1.PartialObjectMetadata{},
		0,
		cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc},
	)
}

// enqueueProxyCredentials maps Secret events to the cluster Proxy request so they
// do not enter the openshift-config trustedCA ConfigMap reconcile path.
func enqueueProxyCredentials(_ context.Context, _ crclient.Object) []reconcile.Request {
	return []reconcile.Request{{NamespacedName: names.Proxy()}}
}

// add adds a new Controller to mgr with r as the reconcile.Reconciler
func add(mgr manager.Manager, r *ReconcileProxyConfig) error {
	// Create a new controller
	c, err := controller.New("proxyconfig-controller", mgr, controller.Options{Reconciler: r})
	if err != nil {
		return err
	}

	// watch for changes to configmaps in openshift-config
	if err := c.Watch(&source.Informer{
		Informer: r.cmInformer,
		Handler:  &handler.EnqueueRequestForObject{},
	}); err != nil {
		return err
	}

	// Watch source and managed proxy-credentials Secrets; always enqueue the Proxy.
	secretHandler := handler.EnqueueRequestsFromMapFunc(enqueueProxyCredentials)
	if err := c.Watch(&source.Informer{
		Informer: r.sourceSecretInformer,
		Handler:  secretHandler,
	}); err != nil {
		return err
	}
	if err := c.Watch(&source.Informer{
		Informer: r.managedSecretInformer,
		Handler:  secretHandler,
	}); err != nil {
		return err
	}

	// Watch for changes to the proxy resource.
	err = c.Watch(source.Kind[crclient.Object](mgr.GetCache(), &configv1.Proxy{}, &handler.EnqueueRequestForObject{}))
	if err != nil {
		return err
	}

	// Watch for changes to the network resource.
	err = c.Watch(source.Kind[crclient.Object](mgr.GetCache(), &configv1.Network{}, &handler.EnqueueRequestForObject{}))
	if err != nil {
		return err
	}

	// Watch for changes to the infrastructure resource.
	err = c.Watch(source.Kind[crclient.Object](mgr.GetCache(), &configv1.Infrastructure{}, &handler.EnqueueRequestForObject{}))
	if err != nil {
		return err
	}

	return nil
}

// ReconcileProxyConfig reconciles a Proxy object
type ReconcileProxyConfig struct {
	// This client, initialized using mgr.GetClient() above, is a split client
	// that reads objects from the cache and writes to the apiserver.
	client crclient.Client
	status *statusmanager.StatusManager

	cmInformer            cache.SharedIndexInformer
	sourceSecretInformer  cache.SharedIndexInformer
	managedSecretInformer cache.SharedIndexInformer
}

// Reconcile expects request to refer to a configmap object in namespace
// "openshift-config" or another watched resource indicating that the cluster
// Proxy should be reconciled from current state.
func (r *ReconcileProxyConfig) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	defer utilruntime.HandleCrash(r.status.SetDegradedOnPanicAndCrash)

	// ConfigMap events in openshift-config are only for trustedCA; skip if the
	// name does not match Proxy.spec.trustedCA. Other events (Proxy/Network/
	// Infrastructure, and later Secrets remapped to names.Proxy()) fall through.
	if request.Namespace == names.AdditionalTrustBundleConfigMapNamespace {
		log.Printf("Reconciling additional trust bundle configmap '%s/%s'", request.Namespace, request.Name)
		if err := r.configMapIsProxyTrustedCA(ctx, request.Name); err != nil {
			log.Printf("configmap '%s/%s' name differs from trustedCA of proxy '%s' or trustedCA not set; "+
				"reconciliation will be skipped", request.Namespace, request.Name, names.ProxyConfig)
			return reconcile.Result{}, nil
		}
	}

	log.Printf("Reconciling proxy '%s'", names.ProxyConfig)
	proxyConfig := &configv1.Proxy{}
	if err := r.client.Get(ctx, names.Proxy(), proxyConfig); err != nil {
		if apierrors.IsNotFound(err) {
			// Request object not found, could have been deleted after reconcile request.
			// Return and don't requeue
			log.Println("proxy not found; reconciliation will be skipped")
			return reconcile.Result{}, nil
		}
		// Error reading the object - requeue the request.
		return reconcile.Result{}, fmt.Errorf("failed to get proxy '%s': %w", names.ProxyConfig, err)
	}

	trustBundle, err := r.reconcileProxy(ctx, proxyConfig)
	if err != nil {
		return reconcile.Result{}, err
	}

	// Make sure the trust bundle configmap is in sync with the api server.
	if err := r.syncTrustedCABundle(ctx, trustBundle); err != nil {
		log.Printf("Failed to sync additional trust bundle configmap %s/%s: %v", trustBundle.Namespace,
			trustBundle.Name, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "TrustBundleSyncFailure",
			fmt.Sprintf("Additional trust bundle configmap '%s/%s' not synced (%v)", trustBundle.Namespace,
				trustBundle.Name, err))
		return reconcile.Result{}, fmt.Errorf("failed to sync additional trust bundle configmap %s/%s: %w",
			trustBundle.Namespace, trustBundle.Name, err)
	}

	r.status.SetNotDegraded(ctx, statusmanager.ProxyConfig)
	log.Printf("Reconciling proxy '%s' complete", names.ProxyConfig)

	return reconcile.Result{}, nil
}

// reconcileProxy validates the Proxy, builds the trust bundle ConfigMap, and
// syncs Proxy.status. The caller is responsible for syncing the trust bundle
// to the API server and clearing Degraded on success.
func (r *ReconcileProxyConfig) reconcileProxy(ctx context.Context, proxyConfig *configv1.Proxy) (*corev1.ConfigMap, error) {
	validate := true
	// A nil proxy is generated by upgrades and installs not requiring a proxy.
	// credentialsSecret alone must still run validation (it requires proxy URLs).
	if !isSpecHTTPProxySet(&proxyConfig.Spec) &&
		!isSpecHTTPSProxySet(&proxyConfig.Spec) &&
		!isSpecNoProxySet(&proxyConfig.Spec) &&
		!isSpecCredentialsSecretSet(&proxyConfig.Spec) {
		log.Printf("httpProxy, httpsProxy and noProxy not defined for proxy '%s'; validation will be skipped",
			proxyConfig.Name)
		validate = false
	}

	if validate {
		if err := r.ValidateProxyConfig(ctx, &proxyConfig.Spec); err != nil {
			log.Printf("Failed to validate proxy '%s': %v", proxyConfig.Name, err)
			reason := "InvalidProxyConfig"
			if isProxyCredentialsError(err) {
				reason = names.ProxyCredentialsInvalidReason
			}
			r.status.SetDegraded(ctx, statusmanager.ProxyConfig, reason,
				fmt.Sprintf("The configuration is invalid for proxy '%s' (%v). "+
					"Use 'oc edit proxy.config.openshift.io %s' to fix.", proxyConfig.Name, err, proxyConfig.Name))
			return nil, fmt.Errorf("failed to validate proxy '%s': %w", proxyConfig.Name, err)
		}
	}

	var trustBundle *corev1.ConfigMap
	var err error
	if !isSpecTrustedCASet(&proxyConfig.Spec) {
		// Create a configmap containing the system trust bundle.
		if trustBundle, err = r.generateSystemTrustBundle(); err != nil {
			log.Printf("Failed to generate system trust bundle configmap '%s/%s': %v",
				names.TrustedCABundleConfigMapNamespace, names.TrustedCABundleConfigMapName, err)
			r.status.SetDegraded(ctx, statusmanager.ProxyConfig, "GenerateConfigMapFailure",
				fmt.Sprintf("failed to generate system trust bundle configmap '%s/%s (%v).",
					names.TrustedCABundleConfigMapNamespace, names.TrustedCABundleConfigMapName, err))
			return nil, fmt.Errorf("failed to generate system trust bundle configmap '%s/%s': %w",
				names.TrustedCABundleConfigMapNamespace, names.TrustedCABundleConfigMapName, err)
		}
	} else {
		// Validate trustedCA of proxy spec.
		proxyData, systemData, err := r.validateTrustedCA(ctx, proxyConfig.Spec.TrustedCA.Name)
		if err != nil {
			log.Printf("Failed to validate trustedCA for proxy '%s': %v", proxyConfig.Name, err)
			r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "InvalidProxyConfig",
				fmt.Sprintf("The configuration is invalid for proxy '%s' (%v). "+
					"Use 'oc edit proxy.config.openshift.io %s' to fix.", proxyConfig.Name, err, proxyConfig.Name))
			return nil, fmt.Errorf("failed to validate trustedCA for proxy '%s': %w",
				proxyConfig.Name, err)
		}

		// Create a configmap containing the merged proxy.trustedCA/system bundles.
		trustBundle, err = r.mergeTrustBundlesToConfigMap(proxyData, systemData)
		if err != nil {
			log.Printf("Failed to merge trustedCA and system bundles for proxy '%s': %v", proxyConfig.Name, err)
			r.status.SetDegraded(ctx, statusmanager.ProxyConfig, "ProxyCAMergeFailure",
				fmt.Sprintf("The configuration is invalid for proxy '%s' (%v). "+
					"Use 'oc edit proxy.config.openshift.io %s' to fix.", proxyConfig.Name, err, proxyConfig.Name))
			return nil, fmt.Errorf("failed to merge trustedCA and system bundles for proxy '%s': %w",
				proxyConfig.Name, err)
		}
	}

	infraConfig := &configv1.Infrastructure{}
	netConfig := &configv1.Network{}
	clusterConfig := &corev1.ConfigMap{}

	// Only proceed if the required config objects can be collected.
	if err := r.client.Get(ctx, types.NamespacedName{Name: names.ClusterConfig}, infraConfig); err != nil {
		log.Printf("Failed to get infrastructure config '%s': %v", names.ClusterConfig, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "InfraConfigError",
			fmt.Sprintf("Error getting infrastructure config %s: %v", names.ClusterConfig, err))
		return nil, fmt.Errorf("failed to get infrastructure config '%s': %w", names.ClusterConfig, err)
	}
	if err := r.client.Get(ctx, types.NamespacedName{Name: names.ClusterConfig}, netConfig); err != nil {
		log.Printf("Failed to get network config '%s': %v", names.ClusterConfig, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "NetworkConfigError",
			fmt.Sprintf("Error getting network config '%s': %v.", names.ClusterConfig, err))
		return nil, fmt.Errorf("failed to get network config '%s': %w", names.ClusterConfig, err)
	}
	if err := r.client.Get(ctx, types.NamespacedName{Name: "cluster-config-v1", Namespace: "kube-system"},
		clusterConfig); err != nil {
		log.Printf("Failed to get configmap '%s/%s': %v", clusterConfig.Namespace, clusterConfig.Name, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "ClusterConfigError",
			fmt.Sprintf("Error getting cluster config configmap '%s/%s': %v.", clusterConfig.Namespace,
				clusterConfig.Name, err))
		return nil, fmt.Errorf("failed to get configmap '%s/%s': %w", clusterConfig.Namespace, clusterConfig.Name, err)
	}
	noProxy, err := computeNoProxy(proxyConfig, infraConfig, netConfig, clusterConfig)
	if err != nil {
		log.Printf("Could not compute noProxy for proxy '%s': %v", proxyConfig.Name, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "StatusError",
			fmt.Sprintf("Could not update proxy '%s' status: %v", proxyConfig.Name, err))
		return nil, fmt.Errorf("failed to compute noProxy for proxy '%s': %w", names.ProxyConfig, err)
	}

	resolved, err := r.resolveProxyCredentials(ctx, &proxyConfig.Spec)
	if err != nil {
		// Validation already ran; a failure here is unexpected but treat as credentials error.
		log.Printf("Failed to resolve proxy credentials for '%s': %v", proxyConfig.Name, err)
		reason := "InvalidProxyConfig"
		if isProxyCredentialsError(err) {
			reason = names.ProxyCredentialsInvalidReason
		}
		r.status.SetDegraded(ctx, statusmanager.ProxyConfig, reason,
			fmt.Sprintf("The configuration is invalid for proxy '%s' (%v). "+
				"Use 'oc edit proxy.config.openshift.io %s' to fix.", proxyConfig.Name, err, proxyConfig.Name))
		return nil, fmt.Errorf("failed to resolve proxy credentials for '%s': %w", proxyConfig.Name, err)
	}

	// HyperShift (CPO/HCCO) owns the guest managed Secret and status.credentialsSecret.
	// CNO still validates (including readiness probes with Secret credentials) and
	// syncs status URLs as today, but must not fight HCCO over the Secret publication.
	publishCredentials := !hypershift.NewHyperShiftConfig().Enabled
	credentialsSecretName := proxyConfig.Status.CredentialsSecret.Name
	if publishCredentials {
		credentialsSecretName = ""
		if resolved.secretMode {
			// Publish the managed Secret before updating status so consumers that
			// watch status.credentialsSecret never see a dangling reference.
			if err := r.syncManagedProxyCredentialsSecret(ctx, resolved, noProxy); err != nil {
				log.Printf("Could not sync managed proxy credentials secret for '%s': %v", proxyConfig.Name, err)
				r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "ProxyCredentialsSyncFailure",
					fmt.Sprintf("Could not sync managed proxy credentials secret for '%s': %v", proxyConfig.Name, err))
				return nil, fmt.Errorf("failed to sync managed proxy credentials secret: %w", err)
			}
			credentialsSecretName = names.ProxyCredentialsSecretName
		}
	}

	// Update proxy status (spec URLs copied as-is; credentialsSecret set in Secret mode).
	if err := r.syncProxyStatus(ctx, proxyConfig, noProxy, credentialsSecretName); err != nil {
		log.Printf("Could not sync proxy '%s' status: %v", proxyConfig.Name, err)
		r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "StatusError",
			fmt.Sprintf("Could not update proxy '%s' status: %v", proxyConfig.Name, err))
		return nil, fmt.Errorf("failed to sync proxy '%s': %w", names.ProxyConfig, err)
	}

	// Inline mode: after status no longer references the managed Secret, delete it.
	// Also covers leftover Secrets when status already has no reference.
	if publishCredentials && !resolved.secretMode {
		if err := r.deleteManagedProxyCredentialsSecret(ctx); err != nil {
			log.Printf("Could not delete managed proxy credentials secret for '%s': %v", proxyConfig.Name, err)
			r.status.MaybeSetDegraded(ctx, statusmanager.ProxyConfig, "ProxyCredentialsSyncFailure",
				fmt.Sprintf("Could not delete managed proxy credentials secret for '%s': %v", proxyConfig.Name, err))
			return nil, fmt.Errorf("failed to delete managed proxy credentials secret: %w", err)
		}
	}

	return trustBundle, nil
}

// isSpecHTTPProxySet returns true if spec.httpProxy of
// proxyConfig is set.
func isSpecHTTPProxySet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.HTTPProxy) > 0
}

// isSpecHTTPSProxySet returns true if spec.httpsProxy of
// proxyConfig is set.
func isSpecHTTPSProxySet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.HTTPSProxy) > 0
}

// isSpecNoProxySet returns true if spec.NoProxy of proxyConfig is set.
func isSpecNoProxySet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.NoProxy) > 0
}

// isSpecReadinessEndpointsSet returns true if spec.readinessEndpoints of
// proxyConfig is set.
func isSpecReadinessEndpointsSet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.ReadinessEndpoints) > 0
}

// isSpecTrustedCASet returns true if spec.trustedCA of proxyConfig is set.
func isSpecTrustedCASet(proxyConfig *configv1.ProxySpec) bool {
	return len(proxyConfig.TrustedCA.Name) > 0
}

// mergeTrustBundlesToConfigMap merges the additionalData with systemData
// into a single byte slice, ensures the merged byte slice contains valid
// PEM encoded certificates, embeds the merged byte slice into a ConfigMap
// named "trusted-ca-bundle" in namespace "openshift-config-managed" and
// returns the ConfigMap. It's the caller's responsibility to create the
// ConfigMap in the api server.
func (r *ReconcileProxyConfig) mergeTrustBundlesToConfigMap(additionalData, systemData []byte) (*corev1.ConfigMap, error) {
	if len(additionalData) == 0 {
		return nil, fmt.Errorf("failed to merge ca bundles, additional trust bundle is empty")
	}
	if len(systemData) == 0 {
		return nil, fmt.Errorf("failed to merge ca bundles, system trust bundle is empty")
	}

	combinedTrustData := []byte{}
	combinedTrustData = append(combinedTrustData, additionalData...)
	// add a newline here so that CVO can digest user and system certs correctly
	combinedTrustData = append(combinedTrustData, []byte("\n")...)
	combinedTrustData = append(combinedTrustData, systemData...)

	mergedCfgMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      names.TrustedCABundleConfigMapName,
			Namespace: names.TrustedCABundleConfigMapNamespace,
			Annotations: map[string]string{
				names.OpenShiftComponent: names.ClusterNetworkOperatorJiraComponent,
			},
		},
		Data: map[string]string{
			names.TrustedCABundleConfigMapKey: string(combinedTrustData),
		},
	}
	if _, err := r.validateTrustBundle(mergedCfgMap); err != nil {
		return nil, fmt.Errorf("failed to validate merged configmap '%s/%s': %w", mergedCfgMap.Namespace,
			mergedCfgMap.Name, err)
	}

	return mergedCfgMap, nil
}

// syncTrustedCABundle checks if ConfigMap named "trusted-ca-bundle"
// in namespace "openshift-config-managed" exists, creating trustedCABundle
// if it doesn't exist or comparing the configmap data values and updating
// trustedCABundle if the values differ.
func (r *ReconcileProxyConfig) syncTrustedCABundle(ctx context.Context, trustedCABundle *corev1.ConfigMap) error {
	currentCfgMap := &corev1.ConfigMap{}
	if err := r.client.Get(ctx, names.TrustedCABundleConfigMap(), currentCfgMap); err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("failed to get trusted CA bundle configmap '%s/%s': %w",
				trustedCABundle.Namespace, trustedCABundle.Name, err)
		}
		if err := r.client.Create(ctx, trustedCABundle); err != nil {
			return fmt.Errorf("failed to create trusted CA bundle configmap '%s/%s': %w",
				trustedCABundle.Namespace, trustedCABundle.Name, err)
		}
	}

	if !configMapsEqual(names.TrustedCABundleConfigMapKey, currentCfgMap, trustedCABundle) {
		if err := r.client.Update(ctx, trustedCABundle); err != nil {
			return fmt.Errorf("failed to update trusted CA bundle configmap '%s/%s': %w",
				trustedCABundle.Namespace, trustedCABundle.Name, err)
		}
	}

	return nil
}

// configMapsEqual compares the data key values between
// a and b ConfigMaps, returning true if they are equal.
func configMapsEqual(key string, a, b *corev1.ConfigMap) bool {
	if a.Annotations[names.OpenShiftComponent] != b.Annotations[names.OpenShiftComponent] {
		return false
	}
	return a.Data[key] == b.Data[key]
}

// generateSystemTrustBundle creates a ConfigMap object named
// "trusted-ca-bundle" in namespace "openshift-config-managed". The ConfigMap
// consists of a data key named "ca-bundle.crt" that contains a validated
// system trust bundle. It's the caller's responsibility to create the
// ConfigMap in the api server.
func (r *ReconcileProxyConfig) generateSystemTrustBundle() (*corev1.ConfigMap, error) {
	bundleData, err := r.validateSystemTrustBundle(names.SystemTrustBundle)
	if err != nil {
		return nil, fmt.Errorf("failed to validate trust bundle %s: %w", names.SystemTrustBundle, err)
	}

	cfgMap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      names.TrustedCABundleConfigMapName,
			Namespace: names.TrustedCABundleConfigMapNamespace,
			Annotations: map[string]string{
				names.OpenShiftComponent: names.ClusterNetworkOperatorJiraComponent,
			},
		},
		Data: map[string]string{
			names.TrustedCABundleConfigMapKey: string(bundleData),
		},
	}

	return cfgMap, nil
}

// configMapIsProxyTrustedCA returns an error if cfgMapName does not match the
// ConfigMap name referenced by proxy "cluster" trustedCA.
func (r *ReconcileProxyConfig) configMapIsProxyTrustedCA(ctx context.Context, cfgMapName string) error {
	proxyConfig := &configv1.Proxy{}
	err := r.client.Get(ctx, names.Proxy(), proxyConfig)
	if err != nil {
		return fmt.Errorf("failed to get proxy '%s': %w", names.ProxyConfig, err)
	}

	if proxyConfig.Spec.TrustedCA.Name != cfgMapName {
		return fmt.Errorf("configmap name '%s' does not match proxy trustedCA name '%s'", cfgMapName,
			proxyConfig.Spec.TrustedCA.Name)
	}

	return nil
}
