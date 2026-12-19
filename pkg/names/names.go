package names

import "k8s.io/apimachinery/pkg/types"

// some names

// OperatorConfig is the name of the CRD that defines the complete
// operator configuration
const OperatorConfig = "cluster"

// ClusterConfig is the name of the higher-level cluster configuration
// and status object.
const ClusterConfig = "cluster"

// ProxyConfig is the name of the default proxy object.
const ProxyConfig = "cluster"

// InfrastructureConfig is the name of the default infrastructure object.
const InfrastructureConfig = "cluster"

// AppliedPrefix is the prefix applied to the config maps
// where we store previously applied configuration
const AppliedPrefix = "applied-"

// AppliedNamespace is the namespace where applied configuration
// configmaps are stored.
// Should match 00_namespace.yaml
const AppliedNamespace = "openshift-network-operator"

// MultusNamespace is the namespace where applied configuration
// configmaps are stored.
// Should match 00_namespace.yaml
const MultusNamespace = "openshift-multus"

// AllowlistConfigName is the name of the allowlist ConfigMap
const AllowlistConfigName = "cni-sysctl-allowlist"

// IgnoreObjectErrorAnnotation is an annotation we can set on objects
// to signal to the reconciler that we don't care if they fail to create
// or update. Useful when we want to make a CR for which the CRD may not exist yet.
const IgnoreObjectErrorAnnotation = "networkoperator.openshift.io/ignore-errors"

// CreateOnlyAnnotation is an annotation on all objects that
// tells the CNO reconciliation engine to ignore this object if it already exists.
const CreateOnlyAnnotation = "networkoperator.openshift.io/create-only"

// CreateWaitAnnotation is an annotation on all objects that
// tells the CNO reconciliation engine to ignore creating this object until conditions are met.
const CreateWaitAnnotation = "networkoperator.openshift.io/create-wait"

// BGPVIPPasswordSource identifies a managed BGP peer password copy by its source namespace/name.
const BGPVIPPasswordSource = "networkoperator.openshift.io/bgp-vip-password-source"

// FRRK8sNamespace is the namespace of the frr-k8s operand.
const FRRK8sNamespace = "openshift-frr-k8s"

// PrePatchAnnotation is an annotation whose value is a JSON object applied as a
// strategic-merge-patch to the live object before the SSA apply. This is needed
// when SSA cannot remove a field it does not own (e.g. removing defaulted
// rollingUpdate when switching a Deployment strategy to Recreate).
const PrePatchAnnotation = "networkoperator.openshift.io/pre-patch"

// NonCriticalAnnotation is an annotation on Deployments/DaemonSets to indicate
// that they are not critical to the functioning of the pod network
const NonCriticalAnnotation = "networkoperator.openshift.io/non-critical"

// GenerateStatusLabel can be set by the various Controllers to tell the
// StatusController that this object is relevant, and should be included
// when generating status from deployed pods.
// Currently, this is looked for on Deployments, DaemonSets, and StatefulSets.
// Its value reflects which cluster the resource belongs to. This helps avoid an overlap
// in Hypershift where there can be multiple CNO instances running in the management cluster.
// If the value is empty, the resource is not going to be tracked by StatusController.
const GenerateStatusLabel = "networkoperator.openshift.io/generates-operator-status"

// StandAloneClusterName is a value used for GenerateStatusLabel label when running in non-Hypershift environments
const StandAloneClusterName = "stand-alone"

// NetworkIPFamilyModeAnnotation is an annotation on the OVN networks.operator.openshift.io daemonsets
// to indicate the current IP Family mode of the cluster: "single-stack" or "dual-stack"
const NetworkIPFamilyModeAnnotation = "networkoperator.openshift.io/ip-family-mode"

// ClusterNetworkCIDRsAnnotation is an annotation on the OVN networks.operator.openshift.io daemonsets
// to indicate the current list of clusterNetwork CIDRs available to the cluster.
const ClusterNetworkCIDRsAnnotation = "networkoperator.openshift.io/cluster-network-cidr"

// MasqueradeCIDRsAnnotation is an annotation on the OVN networks.operator.openshift.io resources
// to indicate the list of default masquerade CIDRs. The default masquerade network CIDRs can differ
// from the actual masquerade network CIDRs if it was specified through the
// OVNKubernetesConfig.GatewayConfig.IPv[4|6].InternalMasqueradeSubnet API field.
const MasqueradeCIDRsAnnotation = "networkoperator.openshift.io/default-masquerade-network-cidrs"

// NetworkHybridOverlayAnnotation is an annotation on the OVN networks.operator.io.daemonsets
// to indicate the current state of the Hybrid overlay on the cluster: "enabled" or "disabled"
const NetworkHybridOverlayAnnotation = "networkoperator.openshift.io/hybrid-overlay-status"

// IPsecEnableAnnotation is an annotation on the OVN networks.operator.openshift.io
// daemonsets to indicate if ipsec is enabled for the OVN networks.
const IPsecEnableAnnotation = "networkoperator.openshift.io/ipsec-enabled"

// RolloutHungAnnotation is set to "" if it is detected that a rollout
// (i.e. DaemonSet or Deployment) is not making progress, unset otherwise.
const RolloutHungAnnotation = "networkoperator.openshift.io/rollout-hung"

// CopyFromAnnotation is an annotation that allows copying resources from specified clusters
// value format: cluster/namespace/name
const CopyFromAnnotation = "network.operator.openshift.io/copy-from"

// ClusterNameAnnotation is an annotation that specifies the cluster an object belongs to
const ClusterNameAnnotation = "network.operator.openshift.io/cluster-name"

// RelatedClusterObjectsAnnotation is an annotation that allows deleting resources for specified clusters
// value format: cluster/group/resource/namespace/name
const RelatedClusterObjectsAnnotation = "network.operator.openshift.io/relatedClusterObjects"

// MultusValidatingWebhook is the name of the ValidatingWebhookConfiguration for multus-admission-controller
// that is used in multus admission controller deployment
const MultusValidatingWebhook = "multus.openshift.io"

// AdditionalTrustBundleConfigMapNamespace is the namespace for one or more
// ConfigMaps that contain user provided trusted CA bundles.
const AdditionalTrustBundleConfigMapNamespace = "openshift-config"

// TrustedCABundleConfigMapKey is the name of the data key containing
// the PEM encoded trust bundle.
const TrustedCABundleConfigMapKey = "ca-bundle.crt"

// TrustedCABundleConfigMapName is the name of the ConfigMap
// containing the combined user/system trust bundle.
const TrustedCABundleConfigMapName = "trusted-ca-bundle"

// TrustedCABundleConfigMapNamespace is the namespace that hosts the
// ADDL_TRUST_BUNDLE_CONFIGMAP and TRUST_BUNDLE_CONFIGMAP
// ConfigMaps.
const TrustedCABundleConfigMapNamespace = "openshift-config-managed"

// TrustedCABundleConfigMapLabel is the name of the label that
// determines whether or not to inject the combined ca certificate
const TrustedCABundleConfigMapLabel = "config.openshift.io/inject-trusted-cabundle"

// ProxyCredentialsSourceNamespace is the namespace of the admin-provided
// proxy credentials Secret referenced by Proxy.spec.credentialsSecret.
// Same as AdditionalTrustBundleConfigMapNamespace (openshift-config).
const ProxyCredentialsSourceNamespace = AdditionalTrustBundleConfigMapNamespace

// ProxyCredentialsSecretName is the name of the CNO-managed Secret that
// publishes validated proxy URLs with credentials for platform consumers.
const ProxyCredentialsSecretName = "proxy-credentials"

// ProxyCredentialsSecretNamespace is the namespace of the managed
// proxy-credentials Secret (openshift-config-managed).
const ProxyCredentialsSecretNamespace = TrustedCABundleConfigMapNamespace

// Keys in the admin-provided source Secret (openshift-config).
const (
	ProxyCredentialsSourceUsernameKey = "username"
	ProxyCredentialsSourcePasswordKey = "password"
)

// Keys in the managed proxy-credentials Secret (openshift-config-managed).
const (
	ProxyCredentialsManagedHTTPProxyKey  = "httpProxy"
	ProxyCredentialsManagedHTTPSProxyKey = "httpsProxy"
	ProxyCredentialsManagedNoProxyKey    = "noProxy"
)

// ProxyCredentialsInvalidReason is the ClusterOperator Degraded reason used when
// Proxy.spec.credentialsSecret validation fails.
const ProxyCredentialsInvalidReason = "ProxyCredentialsInvalid"

// SystemTrustBundle is the full path to the file containing
// the system trust bundle.
const SystemTrustBundle = "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem"

// OpenShiftComponent mirrors https://github.com/openshift/api/blob/master/annotations/annotations.go#L33 but a zero-diff
// tidy and vendor result in a non-building project, so working from a copy here until the next dep update.
const OpenShiftComponent = "openshift.io/owning-component"

// ClusterNetworkOperatorJiraComponent is the jira component name for the cluster-network-operator
const ClusterNetworkOperatorJiraComponent = "Networking / cluster-network-operator"

const (
	// MachineConfigLabelRoleKey label key for machine config role.
	MachineConfigLabelRoleKey = "machineconfiguration.openshift.io/role"
)

var (
	masterRoleMachineConfigLabel            = map[string]string{MachineConfigLabelRoleKey: "master"}
	workerRoleMachineConfigLabel            = map[string]string{MachineConfigLabelRoleKey: "worker"}
	userDefinedIPsecMachineConfigAnnotation = map[string]string{"user-ipsec-machine-config": "true"}
)

// MasterRoleMachineConfigLabel returns machine config label
// for master role.
func MasterRoleMachineConfigLabel() map[string]string {
	return masterRoleMachineConfigLabel
}

// WorkerRoleMachineConfigLabel returns machine config label
// for worker role.
func WorkerRoleMachineConfigLabel() map[string]string {
	return workerRoleMachineConfigLabel
}

// UserDefinedIPsecMachineConfigAnnotation returns annotation for IPsec machine configs deployed by
// user explicitly. When user deploys their own machine config for installing and configuring specific
// version of libreswan, then corresponding master and worker role machine configs annotation must
// have `user-ipsec-machine-config: true`. When CNO finds machine configs with the annotation, then
// it skips rendering its own IPsec machine configs and reuse already deployed user machine configs
// for the ovn-ipsec-host daemonset.
func UserDefinedIPsecMachineConfigAnnotation() map[string]string {
	return userDefinedIPsecMachineConfigAnnotation
}

// Proxy returns the namespaced name "cluster" in the
// default namespace.
func Proxy() types.NamespacedName {
	return types.NamespacedName{
		Name: ProxyConfig,
	}
}

// TrustedCABundleConfigMap returns the namespaced name of the ConfigMap
// openshift-config-managed/trusted-ca-bundle trust bundle.
func TrustedCABundleConfigMap() types.NamespacedName {
	return types.NamespacedName{
		Namespace: TrustedCABundleConfigMapNamespace,
		Name:      TrustedCABundleConfigMapName,
	}
}

// ProxyCredentialsSecret returns the namespaced name of the managed
// openshift-config-managed/proxy-credentials Secret.
func ProxyCredentialsSecret() types.NamespacedName {
	return types.NamespacedName{
		Namespace: ProxyCredentialsSecretNamespace,
		Name:      ProxyCredentialsSecretName,
	}
}

// constants for namespace and custom resource names

// IngressControllerNamespace is the namespace in which ingress controller objects are created
const IngressControllerNamespace = "openshift-ingress-operator"

// HostNetworkNamespace is the namespace representing host network traffic
// this is also the namespace where to set the ingress label
const HostNetworkNamespace = "openshift-host-network"

// PolicyGroupLabelIngress is the label for the ingress policy group
const PolicyGroupLabelIngress = "policy-group.network.openshift.io/ingress"

// PolicyGroupLabelLegacy is the label for the legacy ingress policy group
const PolicyGroupLabelLegacy = "network.openshift.io/policy-group"

// PolicyGroupLabelIngressValue is the label value for policy groups
const PolicyGroupLabelIngressValue = ""

// PolicyGroupLabelLegacyValue is the value for the legacy policy group label
const PolicyGroupLabelLegacyValue = "ingress"

// DefaultIngressControllerName is the default ingress controller name
const DefaultIngressControllerName = "default"

// IPFamilySingleStack is the single stack IP family mode
const IPFamilySingleStack = "single-stack"

// IPFamilyDualStack is the dual stack IP family mode
const IPFamilyDualStack = "dual-stack"

// EnvAPIOverrideHost is an environment variable that, if set, allows overriding the host / port
// of the apiserver, but only for rendered manifests. CNO itself will not use it
const EnvAPIOverrideHost = "APISERVER_OVERRIDE_HOST"
const EnvAPIOverridePort = "APISERVER_OVERRIDE_PORT"

// ManagementClusterName provides the name of the management cluster, for use with Hypershift.
const ManagementClusterName = "management"

// DefaultClusterName provides the name of the default cluster, for use with Hypershift (or non-Hypershift)
const DefaultClusterName = "default"

// DashboardNamespace is the namespace where dashboards are created
const DashboardNamespace = "openshift-config-managed"

// DefaultFieldManagerPrefix is the default field manager prefix set on the managed fields.
const DefaultFieldManagerPrefix = "network-operator"

// NetworkDiagnosticsAvailableCondition is the condition type for network diagnostics availability
const NetworkDiagnosticsAvailableCondition string = "NetworkDiagnosticsAvailable"
