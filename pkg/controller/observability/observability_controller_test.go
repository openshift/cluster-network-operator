package observability

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	configv1 "github.com/openshift/api/config/v1"
	operatorv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/cluster-network-operator/pkg/render"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Helper functions for creating test resources

func createTestNetwork(name string, value string) *configv1.Network {
	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}

	if value != "" {
		network.Spec.NetworkObservability = configv1.NetworkObservabilitySpec{
			InstallationPolicy: configv1.NetworkObservabilityInstallationPolicy(value),
		}
	}

	return network
}

func createTestOperatorNetwork(name string) *operatorv1.Network {
	return &operatorv1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
}

func createTestOperatorNetworkWithInstalledCondition(name string) *operatorv1.Network {
	return &operatorv1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Status: operatorv1.NetworkStatus{
			OperatorStatus: operatorv1.OperatorStatus{
				Conditions: []operatorv1.OperatorCondition{
					{
						Type:               NetworkObservabilityInstalledByCNO,
						Status:             operatorv1.ConditionTrue,
						Reason:             "Installed",
						Message:            "Network Observability has been installed. Will not be managed by CNO.",
						LastTransitionTime: metav1.Now(),
					},
				},
			},
		},
	}
}

// createTestOperatorNetworkInstalling returns an operator Network whose
// NetworkObservabilityInstalledByCNO condition is in the in-progress
// InstallingOperator state with a recent transition time, i.e. CNO has applied
// the operator manifest and is waiting for the operator to become available.
func createTestOperatorNetworkInstalling(name string) *operatorv1.Network {
	return createTestOperatorNetworkFailing(name, "InstallingOperator", time.Now())
}

func createTestFlowCollector(name string) *unstructured.Unstructured {
	fc := &unstructured.Unstructured{}
	fc.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "flows.netobserv.io",
		Version: FlowCollectorVersion,
		Kind:    "FlowCollector",
	})
	fc.SetName(name)
	return fc
}

func createTestNamespace(name string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
	}
}

// createTestCNONamespace returns a namespace marked as created by CNO, i.e. one
// that teardown is allowed to delete.
func createTestCNONamespace(name string) *corev1.Namespace {
	ns := createTestNamespace(name)
	ns.Annotations = map[string]string{createdByCNOAnnotation: "true"}
	return ns
}

func createTestInfrastructure(topology configv1.TopologyMode) *configv1.Infrastructure {
	return &configv1.Infrastructure{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
		Status: configv1.InfrastructureStatus{
			ControlPlaneTopology: topology,
		},
	}
}

// createTestClusterVersion returns a ClusterVersion whose status.history holds the
// given versions newest-first, matching how CVO records them (history[0] is current,
// the last entry is the initial install). Each entry gets a distinct Image derived
// from its version, since isClusterUpgraded compares Image. Pass a single version for
// a fresh cluster and two or more differing versions for one that was upgraded.
func createTestClusterVersion(versions ...string) *configv1.ClusterVersion {
	cv := &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
	}
	for _, v := range versions {
		cv.Status.History = append(cv.Status.History, configv1.UpdateHistory{
			Version: v,
			Image:   "quay.io/openshift-release-dev/ocp-release:" + v,
		})
	}
	return cv
}

func createTestCRD(name string) *unstructured.Unstructured {
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "apiextensions.k8s.io",
		Version: "v1",
		Kind:    "CustomResourceDefinition",
	})
	crd.SetName(name)
	return crd
}

func createTestClusterExtension(t *testing.T, name string, installed bool) *unstructured.Unstructured {
	t.Helper()
	ce := &unstructured.Unstructured{}
	ce.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "olm.operatorframework.io",
		Version: "v1",
		Kind:    "ClusterExtension",
	})
	ce.SetName(name)

	// Set status conditions
	conditions := []any{
		map[string]any{
			"type": "Installed",
			"status": func() string {
				if installed {
					return "True"
				}
				return "False"
			}(),
			"reason":  "InstallSucceeded",
			"message": "ClusterExtension installed successfully",
		},
	}
	if err := unstructured.SetNestedSlice(ce.Object, conditions, "status", "conditions"); err != nil {
		t.Fatalf("Failed to set status conditions: %v", err)
	}
	return ce
}

func createTestCSV(name, phase string) *unstructured.Unstructured {
	csv := &unstructured.Unstructured{}
	csv.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "operators.coreos.com",
		Version: "v1alpha1",
		Kind:    "ClusterServiceVersion",
	})
	csv.SetName(name)
	csv.SetNamespace(OperatorNamespace)
	_ = unstructured.SetNestedField(csv.Object, phase, "status", "phase")

	return csv
}

func createTempManifest(t *testing.T, content string) string {
	t.Helper()
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "manifest.yaml")
	err := os.WriteFile(filePath, []byte(content), 0644)
	if err != nil {
		t.Fatalf("Failed to create temp manifest: %v", err)
	}
	return filePath
}

// Helper function to create a feature gate with NetworkObservabilityInstall enabled
func createEnabledFeatureGate() featuregates.FeatureGate {
	return featuregates.NewFeatureGate(
		[]configv1.FeatureGateName{"NetworkObservabilityInstall"},
		[]configv1.FeatureGateName{},
	)
}

// Test shouldInstallAndSetCondition()

func TestShouldInstallNetworkObservability_NilNonSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec:       configv1.NetworkSpec{
			// NetworkObservability not set: Default behavior should install on non-SNO
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

func TestShouldInstallNetworkObservability_NilSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec:       configv1.NetworkSpec{
			// NetworkObservability not set: Default behavior should NOT install on SNO
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).WithStatusSubresource(&operatorv1.Network{}).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())
}

func TestShouldInstallNetworkObservability_ExplicitInstallAndEnableNonSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable,
			},
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

func TestShouldInstallNetworkObservability_ExplicitInstallAndEnableSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable, // Explicit InstallAndEnable: install even on SNO
			},
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

func TestShouldInstallNetworkObservability_ExplicitNoAction(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: configv1.NetworkObservabilityNoAction,
			},
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).WithStatusSubresource(&operatorv1.Network{}).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())
}

func TestShouldInstallNetworkObservability_EmptyStringNonSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: "", // Empty string: default behavior (install on non-SNO)
			},
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

// TestShouldInstallNetworkObservability_SNOSetsReason verifies the first evaluation on a
// single control-plane cluster with the default policy records the SNO reason and message.
func TestShouldInstallNetworkObservability_SNOSetsReason(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}} // default policy
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("SNO"))
	g.Expect(cond.Message).To(Equal("Single control-plane cluster. Network Observability will not be installed, even if control-plane nodes are added later."))
}

// TestShouldInstallNetworkObservability_SNOLatchedAgainstTopologyChange verifies that
// once SNO is recorded, the default policy keeps it latched even after control-plane
// nodes are added, so CNO does not silently start an install the user never requested.
func TestShouldInstallNetworkObservability_SNOLatchedAgainstTopologyChange(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Default policy, SNO recorded earlier, cluster is now highly available.
	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}}
	operatorNetwork := createTestOperatorNetworkFailing("cluster", "SNO", time.Now())
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())
}

// TestShouldInstallNetworkObservability_SNOOverriddenByInstallAndEnable verifies that an
// explicit InstallAndEnable installs after SNO was recorded, so InstallAndEnable behaves
// the same whether set before or after SNO — regardless of current topology.
func TestShouldInstallNetworkObservability_SNOOverriddenByInstallAndEnable(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	for _, topology := range []configv1.TopologyMode{configv1.SingleReplicaTopologyMode, configv1.HighlyAvailableTopologyMode} {
		t.Run(string(topology), func(t *testing.T) {
			g := NewGomegaWithT(t)

			network := &configv1.Network{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
				Spec: configv1.NetworkSpec{
					NetworkObservability: configv1.NetworkObservabilitySpec{
						InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable,
					},
				},
			}
			operatorNetwork := createTestOperatorNetworkFailing("cluster", "SNO", time.Now())
			infra := createTestInfrastructure(topology)

			client := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(network, operatorNetwork, infra).
				WithStatusSubresource(&operatorv1.Network{}).
				Build()
			r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

			result, err := r.shouldInstallAndSetCondition(t.Context())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(result).To(BeTrue())
		})
	}
}

// TestShouldInstallNetworkObservability_FreshClusterInstalls verifies that a cluster
// whose current version matches its initial-install version (never upgraded) still
// installs under the default policy.
func TestShouldInstallNetworkObservability_FreshClusterInstalls(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}} // default policy
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersion("5.0.0")

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra, cv).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

// TestShouldInstallNetworkObservability_UpgradedClusterSkips verifies that a cluster
// upgraded into this feature (current version differs from the initial install) is not
// auto-enabled under the default policy, and reports the UpgradedCluster reason.
func TestShouldInstallNetworkObservability_UpgradedClusterSkips(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}} // default policy
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersion("5.0.0", "4.22.0")

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("UpgradedCluster"))
	g.Expect(cond.Message).To(Equal("Cluster was upgraded; Network Observability is not enabled on upgrade. Set installationPolicy to InstallAndEnable to install it."))
}

// TestShouldInstallNetworkObservability_UpgradedClusterOverriddenByInstallAndEnable
// verifies that an explicit InstallAndEnable installs even on an upgraded cluster, so
// the upgrade skip behaves like SNO: a safe default, not a hard block.
func TestShouldInstallNetworkObservability_UpgradedClusterOverriddenByInstallAndEnable(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable,
			},
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersion("5.0.0", "4.22.0")

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra, cv).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeTrue())
}

// TestShouldInstallNetworkObservability_UpgradedClusterNoActionWins verifies that an
// explicit NoAction still takes precedence over the upgrade skip (NoAction is checked
// first), so the reported reason stays NoAction rather than UpgradedCluster.
func TestShouldInstallNetworkObservability_UpgradedClusterNoActionWins(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", string(configv1.NetworkObservabilityNoAction))
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersion("5.0.0", "4.22.0")

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("NoAction"))
}

// TestShouldInstallNetworkObservability_UpgradedSNOReportsUpgraded verifies that the
// upgrade check runs before the SNO check, so an upgraded single-node cluster reports
// UpgradedCluster (the more actionable reason) rather than SNO.
func TestShouldInstallNetworkObservability_UpgradedSNOReportsUpgraded(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}} // default policy
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)
	cv := createTestClusterVersion("5.0.0", "4.22.0")

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("UpgradedCluster"))
}

// Test isClusterUpgraded()

func TestIsClusterUpgraded(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}

	tests := []struct {
		name     string
		versions []string // status.history versions, newest first; nil means no ClusterVersion object
		want     bool
	}{
		{name: "fresh single version", versions: []string{"5.0.0"}, want: false},
		{name: "fresh with duplicate entries", versions: []string{"5.0.0", "5.0.0"}, want: false},
		{name: "upgraded major", versions: []string{"5.0.0", "4.22.0"}, want: true},
		{name: "upgraded multiple hops", versions: []string{"5.0.1", "5.0.0", "4.22.0"}, want: true},
		{name: "empty history", versions: []string{}, want: false},
		{name: "no ClusterVersion object", versions: nil, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			builder := fake.NewClientBuilder().WithScheme(scheme)
			if tc.versions != nil {
				builder = builder.WithObjects(createTestClusterVersion(tc.versions...))
			}
			r := &ReconcileObservability{client: builder.Build()}

			got, err := r.isClusterUpgraded(t.Context())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(got).To(Equal(tc.want))
		})
	}
}

// TestIsClusterUpgraded_DistinctImagesSameVersion covers releases whose history
// entries carry the same (or empty) Version but different Images. Version is optional,
// so comparing it would miss the upgrade; comparing Image detects it.
func TestIsClusterUpgraded_DistinctImagesSameVersion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}

	tests := []struct {
		name    string
		history []configv1.UpdateHistory
		want    bool
	}{
		{
			name: "equal non-empty version, distinct images",
			history: []configv1.UpdateHistory{
				{Version: "5.0.0", Image: "quay.io/ocp-release@sha256:new"},
				{Version: "5.0.0", Image: "quay.io/ocp-release@sha256:old"},
			},
			want: true,
		},
		{
			name: "empty version, distinct images",
			history: []configv1.UpdateHistory{
				{Version: "", Image: "quay.io/ocp-release@sha256:new"},
				{Version: "", Image: "quay.io/ocp-release@sha256:old"},
			},
			want: true,
		},
		{
			name: "equal version and image",
			history: []configv1.UpdateHistory{
				{Version: "5.0.0", Image: "quay.io/ocp-release@sha256:same"},
				{Version: "5.0.0", Image: "quay.io/ocp-release@sha256:same"},
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			cv := &configv1.ClusterVersion{
				ObjectMeta: metav1.ObjectMeta{Name: "version"},
			}
			cv.Status.History = tc.history
			r := &ReconcileObservability{client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(cv).Build()}

			got, err := r.isClusterUpgraded(t.Context())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(got).To(Equal(tc.want))
		})
	}
}

// Test isSingleNodeCluster()

func TestIsSingleNodeCluster_SNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}

	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	isSNO, err := r.isSingleNodeCluster(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(isSNO).To(BeTrue())
}

func TestIsSingleNodeCluster_HighlyAvailable(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}

	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	isSNO, err := r.isSingleNodeCluster(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(isSNO).To(BeFalse())
}

// Test Reconcile() - Main Controller Logic

func TestReconcile_IgnoresNonClusterNetwork(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}

	network := createTestNetwork("not-cluster", "InstallAndEnable")
	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network).Build()

	r := &ReconcileObservability{
		client: client,
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "not-cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

func TestReconcile_SkipsWhenDisabled(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Explicitly set to false (opt-out)
	network := createTestNetwork("cluster", "NoAction")
	operatorNetwork := createTestOperatorNetwork("cluster")
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

func TestReconcile_InstallsWhenNil(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with no NetworkObservability field (defaults to enabled on non-SNO)
	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
		Spec: configv1.NetworkSpec{
			// NetworkObservability not set: defaults to enabled on non-SNO
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	operatorNs := createTestNamespace(OperatorNamespace)
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra, operatorNs, cv).Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	// When nil, controller should try to install (opt-out behavior)
	// This will fail because the manifest doesn't exist, but it requeues instead of erroring
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))
}

func TestReconcile_SkipsInstallWhenNilOnSNO(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with no NetworkObservability field on SNO cluster
	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
		Spec: configv1.NetworkSpec{
			// NetworkObservability not set: defaults to disabled on SNO
		},
	}
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.SingleReplicaTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	// On SNO with nil, controller should skip installation
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))

	// Verify that the operator namespace was NOT created
	ns := &corev1.Namespace{}
	nsErr := client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, ns)
	g.Expect(nsErr).To(HaveOccurred())
	g.Expect(nsErr.Error()).To(ContainSubstring("not found"))
}

func TestReconcile_IgnoresNotFound(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// The operator Network CR exists (it is CNO's own singleton) so the
	// FeatureGateDisabled condition can be persisted; the config Network does not.
	operatorNetwork := createTestOperatorNetwork("cluster")
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(operatorNetwork).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client: client,
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// Test isNetObservOperatorInstalled()

func TestIsNetObservOperatorInstalled_CRDExists(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	crd := createTestCRD("flowcollectors.flows.netobserv.io")

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crd).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	installed, err := r.isNetObservOperatorInstalled(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(installed).To(BeTrue())
}

func TestIsNetObservOperatorInstalled_CRDMissing(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	installed, err := r.isNetObservOperatorInstalled(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(installed).To(BeFalse())
}

func TestIsNetObservOperatorInstalled_IgnoresOtherCRDs(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	// An unrelated CRD must not count as the operator being installed.
	crd := createTestCRD("other-crds.example.com")

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crd).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	installed, err := r.isNetObservOperatorInstalled(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(installed).To(BeFalse())
}

// Test isFlowCollectorExists()

func TestIsFlowCollectorExists_True(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(flowCollector).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	exists, err := r.isFlowCollectorExists(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(exists).To(BeTrue())
}

func TestIsFlowCollectorExists_False(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	exists, err := r.isFlowCollectorExists(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(exists).To(BeFalse())
}

func TestIsFlowCollectorExists_OnlyChecksCluster(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	// Create a FlowCollector with a different name
	fcOther := createTestFlowCollector("other")

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(fcOther).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	exists, err := r.isFlowCollectorExists(t.Context())

	// Should return false because we only check for "cluster"
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(exists).To(BeFalse())
}

// Test FlowCollector creation - Note: Full testing requires real manifest files

func TestCreateFlowCollector_ManifestNotFound(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	// Test with non-existent manifest by calling applyManifest directly
	err := r.applyManifest(t.Context(), "/non/existent/path.yaml", "test")

	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("failed to read"))
}

// Test installNetObservOperator()

func TestInstallNetObservOperator_ManifestNotFound(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	// Test applyManifest with non-existent path directly
	err := r.applyManifest(t.Context(), "/non/existent/operator.yaml", "Network Observability Operator")

	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("failed to read"))
}

// Test applyManifest()

func TestApplyManifest_SingleResource(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	manifestContent := `
apiVersion: v1
kind: Namespace
metadata:
  name: test-namespace
`
	manifestPath := createTempManifest(t, manifestContent)

	err := r.applyManifest(t.Context(), manifestPath, "test resource")

	g.Expect(err).NotTo(HaveOccurred())
}

func TestApplyManifest_MultipleResources(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	manifestContent := `
apiVersion: v1
kind: Namespace
metadata:
  name: test-namespace-1
---
apiVersion: v1
kind: Namespace
metadata:
  name: test-namespace-2
`
	manifestPath := createTempManifest(t, manifestContent)

	err := r.applyManifest(t.Context(), manifestPath, "test resources")

	g.Expect(err).NotTo(HaveOccurred())
}

func TestApplyManifest_EmptyDocuments(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	manifestContent := `---
---
`
	manifestPath := createTempManifest(t, manifestContent)

	err := r.applyManifest(t.Context(), manifestPath, "empty resources")

	// Should not error on empty documents
	g.Expect(err).NotTo(HaveOccurred())
}

func TestApplyManifest_InvalidYAML(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	manifestContent := `
invalid: yaml: content:
  - broken
    indentation
`
	manifestPath := createTempManifest(t, manifestContent)

	err := r.applyManifest(t.Context(), manifestPath, "invalid resource")

	g.Expect(err).To(HaveOccurred())
}

// Integration Tests

// TestReconcile_SkipsFlowCollectorWhenExists tests that reconciliation
// doesn't try to create FlowCollector if it already exists
func TestReconcile_SkipsFlowCollectorWhenExists(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)
	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension, flowCollector).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	// Should complete without error
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestReconcile_SurfacesFlowCollectorApplyFailure verifies that once the operator is
// installed (FlowCollector CRD present) but creating the FlowCollector instance fails,
// the condition reports FlowCollectorApplyFailed with the underlying cause.
func TestReconcile_SurfacesFlowCollectorApplyFailure(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io") // operator installed
	// No FlowCollector instance, so Reconcile enters the creation phase. The real
	// FlowCollector manifest path does not resolve from the test working directory,
	// so the apply fails and the condition surfaces the apply failure.

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("FlowCollectorApplyFailed"))
	// The message must carry the underlying cause, not just restate the reason.
	g.Expect(cond.Message).To(ContainSubstring("manifest"))
}

// TestReconcile_SkipsInstallWhenExists tests that reconciliation
// doesn't try to install operator if it already exists
func TestReconcile_SkipsInstallWhenExists(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)
	operatorNs := createTestNamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension, operatorNs).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Since operator is already installed, it should proceed to FlowCollector creation
	// which will fail (manifest doesn't exist) but will requeue instead of erroring
	result, err := r.Reconcile(t.Context(), req)

	// We expect no error, just a requeue
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))
}

// Edge Case Tests

// TestReconcile_MultipleInvocations tests that multiple reconciliations
// handle idempotency correctly
func TestReconcile_MultipleInvocations(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)
	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension, flowCollector).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// First reconciliation
	result1, err1 := r.Reconcile(t.Context(), req)
	g.Expect(err1).NotTo(HaveOccurred())
	g.Expect(result1).To(Equal(reconcile.Result{}))

	// Second reconciliation should be idempotent
	result2, err2 := r.Reconcile(t.Context(), req)
	g.Expect(err2).NotTo(HaveOccurred())
	g.Expect(result2).To(Equal(reconcile.Result{}))

	// Results should be the same
	g.Expect(result1).To(Equal(result2))
}

// TestReconcile_OperatorNotReady tests reconciliation when operator exists
// but is not ready yet
func TestReconcile_OperatorNotReady(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	// CSV exists but not in Succeeded phase
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", false)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	result, err := r.Reconcile(ctx, req)

	// Controller returns no error, but should requeue after failing FlowCollector creation
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))
}

// TestReconcile_FlowCollectorDeleted tests that reconciliation does not recreate
// FlowCollector if it was previously deployed and then deleted (default policy)
func TestReconcile_FlowCollectorDeleted(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with the deployed condition set (simulating previous successful deployment)
	// FlowCollector is NOT present (deleted)
	// Use default policy (empty string) - which should NOT reinstall after deployment
	network := createTestNetwork("cluster", "")
	operatorNetwork := createTestOperatorNetworkWithInstalledCondition("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should skip everything since deployment condition is set
	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestReconcile_OperatorDeleted tests that operator is not reinstalled after deletion if previously deployed (default policy)
func TestReconcile_OperatorDeleted(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with the deployed condition set (simulating previous successful deployment)
	// Operator subscription and CSV are NOT present (simulating deletion)
	// Use default policy (empty string) - which should NOT reinstall after deployment
	network := createTestNetwork("cluster", "")
	operatorNetwork := createTestOperatorNetworkWithInstalledCondition("cluster")
	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, flowCollector).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should skip everything since deployment condition is set
	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestReconcile_BothDeleted tests that nothing is reinstalled when both operator and FlowCollector are deleted (default policy)
func TestReconcile_BothDeleted(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with the deployed condition set (simulating previous successful deployment)
	// Neither operator nor FlowCollector are present (both deleted)
	// Use default policy (empty string) - which should NOT reinstall after deployment
	network := createTestNetwork("cluster", "")
	operatorNetwork := createTestOperatorNetworkWithInstalledCondition("cluster")

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should skip everything since deployment condition is set
	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestReconcile_InstallAndEnable_DoesNotReinstallWhenDeployed tests that InstallAndEnable
// policy does NOT reinstall when already deployed (same behavior as default policy)
func TestReconcile_InstallAndEnable_DoesNotReinstallWhenDeployed(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with InstallAndEnable policy and deployed condition set
	// FlowCollector is NOT present (deleted)
	// InstallAndEnable should NOT reinstall after deployment
	network := createTestNetwork("cluster", string(configv1.NetworkObservabilityInstallAndEnable))
	operatorNetwork := createTestOperatorNetworkWithInstalledCondition("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should skip everything since deployment condition is set
	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestShouldInstallNetworkObservability_InstallAndEnable_AlreadyDeployed tests that
// InstallAndEnable returns false when already deployed
func TestShouldInstallNetworkObservability_InstallAndEnable_AlreadyDeployed(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.NetworkSpec{
			NetworkObservability: configv1.NetworkObservabilitySpec{
				InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable,
			},
		},
	}
	operatorNetwork := createTestOperatorNetworkWithInstalledCondition("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(network, operatorNetwork, infra).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	result, err := r.shouldInstallAndSetCondition(t.Context())

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(BeFalse()) // Should NOT install when already deployed
}

// TestReconcile_NetworkCRUpdated tests that reconciliation handles
// Network CR updates correctly
func TestReconcile_NetworkCRUpdated(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Start with disabled
	network := createTestNetwork("cluster", "NoAction")
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&configv1.Network{}, &operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// First reconciliation - should skip
	result1, err1 := r.Reconcile(t.Context(), req)
	g.Expect(err1).NotTo(HaveOccurred())
	g.Expect(result1).To(Equal(reconcile.Result{}))

	// Update Network CR to enable observability
	network.Spec.NetworkObservability = configv1.NetworkObservabilitySpec{
		InstallationPolicy: configv1.NetworkObservabilityInstallAndEnable,
	}
	err := client.Update(t.Context(), network)
	g.Expect(err).NotTo(HaveOccurred())

	// Second reconciliation - should now try to install
	// This will fail because manifest doesn't exist, but will requeue instead of erroring
	result2, err2 := r.Reconcile(t.Context(), req)

	// Should requeue, not error
	g.Expect(err2).ToNot(HaveOccurred())
	g.Expect(result2.RequeueAfter).To(Equal(requeueInterval))
}

// Error Scenario Tests

// TestReconcile_PartialFailure_OperatorInstallFails tests recovery
// when operator installation fails
func TestReconcile_PartialFailure_OperatorInstallFails(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&configv1.Network{}, &operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should requeue when install fails (manifest doesn't exist)
	result, err := r.Reconcile(t.Context(), req)

	// Should requeue, not error
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))
}

// TestReconcile_RecoveryAfterOperatorBecomesReady tests that reconciliation
// continues after operator becomes ready
func TestReconcile_RecoveryAfterOperatorBecomesReady(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	// Start with CSV in Installing phase
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", false)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, crd, clusterExtension).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// First reconciliation will fail creating FlowCollector (returns no error but RequeueAfter=30s)
	ctx1, cancel1 := context.WithTimeout(t.Context(), 1*time.Second)
	defer cancel1()

	result1, err1 := r.Reconcile(ctx1, req)
	g.Expect(err1).NotTo(HaveOccurred())
	g.Expect(result1.RequeueAfter).To(Equal(requeueInterval))

	// Update ClusterExtension to Installed status
	conditions := []any{
		map[string]any{
			"type":    "Installed",
			"status":  "True",
			"reason":  "InstallSucceeded",
			"message": "ClusterExtension installed successfully",
		},
	}
	if err := unstructured.SetNestedSlice(clusterExtension.Object, conditions, "status", "conditions"); err != nil {
		t.Fatalf("Failed to set status conditions: %v", err)
	}
	err := client.Update(t.Context(), clusterExtension)
	g.Expect(err).NotTo(HaveOccurred())

	// Second reconciliation should proceed past operator wait
	// and attempt to create FlowCollector (which will fail due to missing manifest)
	ctx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()

	result2, err2 := r.Reconcile(ctx2, req)

	// Should requeue after failing to read FlowCollector manifest
	g.Expect(err2).ToNot(HaveOccurred())
	g.Expect(result2.RequeueAfter).To(Equal(requeueInterval))
}

// Performance/Stress Tests

// TestReconcile_ConcurrentReconciliations tests that multiple concurrent
// reconciliations don't cause issues
func TestReconcile_ConcurrentReconciliations(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)
	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, crd, clusterExtension, flowCollector).
		WithStatusSubresource(&configv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client: client,
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Run 5 concurrent reconciliations
	errChan := make(chan error, 5)
	for range 5 {
		go func() {
			_, err := r.Reconcile(t.Context(), req)
			errChan <- err
		}()
	}

	// Wait for all to complete and collect errors
	var unexpectedErrors []error
	for range 5 {
		if err := <-errChan; err != nil {
			// Filter out 409 conflict errors which are expected when multiple
			// goroutines try to update the same resource status concurrently
			if !errors.IsConflict(err) {
				unexpectedErrors = append(unexpectedErrors, err)
			}
		}
	}

	// Assert no unexpected errors occurred (safe to do in main test goroutine)
	g.Expect(unexpectedErrors).To(BeEmpty(), "All concurrent reconciliations should complete without unexpected errors")
}

// Status Manager Tests

// TestReconcile_SetsConditionFalseOnError tests that NetworkObservabilityInstalledByCNO condition is set to False on errors
func TestReconcile_SetsConditionFalseOnError(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should fail trying to install operator (manifest doesn't exist)
	result, err := r.Reconcile(t.Context(), req)

	// Should requeue without error
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))

	// Verify that NetworkObservabilityInstalledByCNO condition is set to False
	updatedNetwork := &operatorv1.Network{}
	err = client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updatedNetwork)
	g.Expect(err).NotTo(HaveOccurred())

	conditionFound := false
	for _, condition := range updatedNetwork.Status.Conditions {
		if condition.Type == NetworkObservabilityInstalledByCNO {
			conditionFound = true
			g.Expect(condition.Status).To(Equal(operatorv1.ConditionFalse))
			g.Expect(condition.Reason).To(Equal("OperatorApplyFailed"))
			// The message must carry the underlying cause, not just restate the reason.
			g.Expect(condition.Message).To(ContainSubstring("manifest"))
			break
		}
	}
	g.Expect(conditionFound).To(BeTrue(), "NetworkObservabilityInstalledByCNO condition should be set")
}

// TestReconcile_ReappliesManifestWhileInstalling verifies that while the
// condition is already InstallingOperator and the operator (FlowCollector CRD) has not
// appeared, Reconcile reapplies the operator manifest, so OLM resources deleted out
// from under us are recreated instead of silently timing out.
func TestReconcile_ReappliesManifestWhileInstalling(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Point the operator manifest at a temp file that creates a marker namespace,
	// standing in for the OLM resources the real manifest applies.
	origOperatorYAML := OperatorYAML
	OperatorYAML = createTempManifest(t, `
apiVersion: v1
kind: Namespace
metadata:
  name: openshift-netobserv-operator
`)
	defer func() { OperatorYAML = origOperatorYAML }()

	// The default catalog config carries an image, so the install also applies
	// the CatalogSource manifest; point it at the real one.
	origCatalogYAML := CatalogSourceYAML
	CatalogSourceYAML = realManifest("06-catalog-source.yaml")
	defer func() { CatalogSourceYAML = origCatalogYAML }()

	network := createTestNetwork("cluster", "InstallAndEnable")
	// Already InstallingOperator (recent).
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))

	// The manifest was (re)applied even though the condition was already InstallingOperator.
	ns := &corev1.Namespace{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "openshift-netobserv-operator"}, ns)).To(Succeed())

	// Condition stays InstallingOperator with the operator-install message.
	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("InstallingOperator"))
	g.Expect(cond.Message).To(Equal("Installing Network Observability Operator..."))
}

// TestReconcile_RequeuesWhenClusterNotAvailable verifies that when the operator is
// not yet installed and the cluster is not available, Reconcile requeues to recheck
// (rather than applying the Subscription against a cluster OLM cannot resolve on).
func TestReconcile_RequeuesWhenClusterNotAvailable(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersionUnavailable()

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}
	result, err := r.Reconcile(t.Context(), req)

	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(clusterAvailableRequeueInterval))

	// The condition should reflect that we are waiting for the cluster.
	updatedNetwork := &operatorv1.Network{}
	err = client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updatedNetwork)
	g.Expect(err).NotTo(HaveOccurred())

	conditionFound := false
	for _, condition := range updatedNetwork.Status.Conditions {
		if condition.Type == NetworkObservabilityInstalledByCNO {
			conditionFound = true
			g.Expect(condition.Status).To(Equal(operatorv1.ConditionFalse))
			g.Expect(condition.Reason).To(Equal("WaitingForCluster"))
			g.Expect(condition.Message).To(ContainSubstring("Waiting for the cluster"))
			break
		}
	}
	g.Expect(conditionFound).To(BeTrue(), "NetworkObservabilityInstalledByCNO condition should be set")
}

// TestReconcile_SetsConditionTrueOnSuccess tests that NetworkObservabilityInstalledByCNO condition is set to True on success
func TestReconcile_SetsConditionTrueOnSuccess(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkInstalling("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	clusterExtension := createTestClusterExtension(t, "netobserv-operator", true)
	flowCollector := createTestFlowCollector(FlowCollectorName)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, crd, clusterExtension, flowCollector).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should succeed (FlowCollector already exists)
	_, err := r.Reconcile(t.Context(), req)

	g.Expect(err).NotTo(HaveOccurred())

	// Verify that NetworkObservabilityInstalledByCNO condition is set to True
	updatedNetwork := &operatorv1.Network{}
	err = client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updatedNetwork)
	g.Expect(err).NotTo(HaveOccurred())

	conditionFound := false
	for _, condition := range updatedNetwork.Status.Conditions {
		if condition.Type == NetworkObservabilityInstalledByCNO {
			conditionFound = true
			g.Expect(condition.Status).To(Equal(operatorv1.ConditionTrue))
			g.Expect(condition.Reason).To(Equal("Installed"))
			g.Expect(condition.Message).To(Equal("Network Observability has been installed. Will not be managed by CNO."))
			break
		}
	}
	g.Expect(conditionFound).To(BeTrue(), "NetworkObservabilityInstalledByCNO condition should be set")
}

// TestReconcile_SkipsWhenNoActionPolicy tests that reconciliation skips when NoAction policy is set
func TestReconcile_SkipsWhenNoActionPolicy(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "NoAction") // disabled
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should succeed and skip installation
	result, err := r.Reconcile(t.Context(), req)

	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))
}

// TestReconcile_RequeuesOnInfrastructureError tests that reconciliation requeues when Infrastructure lookup fails
func TestReconcile_RequeuesOnInfrastructureError(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Create network with no NetworkObservability field (will trigger SNO check which needs Infrastructure)
	network := &configv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec:       configv1.NetworkSpec{
			// NetworkObservability not set: will trigger SNO check
		},
	}

	// Don't add Infrastructure object - this will cause Get to fail
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
	}

	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// Reconciliation should requeue when checking Infrastructure fails
	result, err := r.Reconcile(t.Context(), req)

	// Should requeue without error (errors are logged and requeued)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))
}

func TestIsFeatureGateEnabled_NilFeatureGate(t *testing.T) {
	g := NewGomegaWithT(t)

	r := &ReconcileObservability{featureGate: nil}

	// Should default to disabled when featureGate is nil
	result := r.isFeatureGateEnabled()
	g.Expect(result).To(BeFalse())
}

func TestIsFeatureGateEnabled_FeatureGateEnabled(t *testing.T) {
	g := NewGomegaWithT(t)

	// Create a feature gate with NetworkObservabilityInstall enabled
	fg := featuregates.NewFeatureGate(
		[]configv1.FeatureGateName{"NetworkObservabilityInstall"},
		[]configv1.FeatureGateName{},
	)

	r := &ReconcileObservability{featureGate: fg}

	result := r.isFeatureGateEnabled()
	g.Expect(result).To(BeTrue())
}

func TestIsFeatureGateEnabled_FeatureGateDisabled(t *testing.T) {
	g := NewGomegaWithT(t)

	// Create a feature gate with NetworkObservabilityInstall disabled
	fg := featuregates.NewFeatureGate(
		[]configv1.FeatureGateName{},
		[]configv1.FeatureGateName{"NetworkObservabilityInstall"},
	)

	r := &ReconcileObservability{featureGate: fg}

	result := r.isFeatureGateEnabled()
	g.Expect(result).To(BeFalse())
}

// Helpers for the install-timeout rollback tests

func createTestSubscription() *unstructured.Unstructured {
	sub := &unstructured.Unstructured{}
	sub.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "Subscription"})
	sub.SetName(OperatorName)
	sub.SetNamespace(OperatorNamespace)
	return sub
}

func createTestOperatorGroup() *unstructured.Unstructured {
	og := &unstructured.Unstructured{}
	og.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1", Kind: "OperatorGroup"})
	og.SetName(OperatorName)
	og.SetNamespace(OperatorNamespace)
	return og
}

// createTestOperatorNetworkFailing returns an operator Network whose
// NetworkObservabilityInstalledByCNO condition is failing with the given reason and
// transitioned at the given time.
func createTestOperatorNetworkFailing(name, reason string, since time.Time) *operatorv1.Network {
	return &operatorv1.Network{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: operatorv1.NetworkStatus{
			OperatorStatus: operatorv1.OperatorStatus{
				Conditions: []operatorv1.OperatorCondition{{
					Type:               NetworkObservabilityInstalledByCNO,
					Status:             operatorv1.ConditionFalse,
					Reason:             reason,
					Message:            "installation in progress",
					LastTransitionTime: metav1.NewTime(since),
				}},
			},
		},
	}
}

// createTestOperatorNetworkTimedOut returns an operator Network whose
// NetworkObservabilityInstalledByCNO condition is failing with the given reason and a
// LastTransitionTime that is older than installTimeout.
func createTestOperatorNetworkTimedOut(name, reason string) *operatorv1.Network {
	return createTestOperatorNetworkFailing(name, reason, time.Now().Add(-installTimeout-time.Minute))
}

// createTestClusterVersionAvailableSince returns a ClusterVersion whose Available
// condition became True at the given time.
func createTestClusterVersionAvailableSince(since time.Time) *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
		Status: configv1.ClusterVersionStatus{
			Conditions: []configv1.ClusterOperatorStatusCondition{{
				Type:               configv1.OperatorAvailable,
				Status:             configv1.ConditionTrue,
				LastTransitionTime: metav1.NewTime(since),
			}},
		},
	}
}

// createTestClusterVersionUnavailable returns a ClusterVersion reporting Available=False.
func createTestClusterVersionUnavailable() *configv1.ClusterVersion {
	return &configv1.ClusterVersion{
		ObjectMeta: metav1.ObjectMeta{Name: "version"},
		Status: configv1.ClusterVersionStatus{
			Conditions: []configv1.ClusterOperatorStatusCondition{{
				Type:               configv1.OperatorAvailable,
				Status:             configv1.ConditionFalse,
				LastTransitionTime: metav1.NewTime(time.Now()),
			}},
		},
	}
}

func TestTeardownNetObservOperator_DeletesResources(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	sub := createTestSubscription()
	og := createTestOperatorGroup()
	csv := createTestCSV("network-observability-operator.v1.12.1", "Installing")
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sub, og, csv, ns).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	g.Expect(r.teardownNetObservOperator(t.Context())).To(Succeed())

	// All OLM resources and the CNO-created namespace should be gone.
	for _, obj := range []*unstructured.Unstructured{createTestSubscription(), createTestOperatorGroup()} {
		err := client.Get(t.Context(), types.NamespacedName{Name: obj.GetName(), Namespace: obj.GetNamespace()}, obj)
		g.Expect(errors.IsNotFound(err)).To(BeTrue())
	}
	gotCSV := createTestCSV("network-observability-operator.v1.12.1", "")
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: gotCSV.GetName(), Namespace: OperatorNamespace}, gotCSV))).To(BeTrue())
	gotNS := &corev1.Namespace{}
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, gotNS))).To(BeTrue())
}

func TestTeardownNetObservOperator_Idempotent(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	// Nothing to delete; teardown must not error.
	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	g.Expect(r.teardownNetObservOperator(t.Context())).To(Succeed())
}

func TestReconcile_TimeoutRollsBackWhenOperatorNotInstalled(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkTimedOut("cluster", "InstallingOperator")
	cv := createTestClusterVersionAvailableSince(time.Now().Add(-installTimeout - time.Minute))
	sub := createTestSubscription()
	og := createTestOperatorGroup()
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv, sub, og, ns).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result).To(Equal(reconcile.Result{}))

	updated := &operatorv1.Network{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	var found bool
	for _, c := range updated.Status.Conditions {
		if c.Type == NetworkObservabilityInstalledByCNO {
			found = true
			g.Expect(c.Reason).To(Equal("OperatorInstallFailed"))
			// The cluster was available and the operator never installed, so the
			// operator-install clock (not the cluster wait) is what timed out.
			g.Expect(c.Message).To(Equal("Failed to install Network Observability Operator within 20 minutes. Rolled back. Will not retry."))
		}
	}
	g.Expect(found).To(BeTrue())

	// The doomed OLM resources and CNO-created namespace should have been rolled back.
	gotSub := createTestSubscription()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub))).To(BeTrue())
	gotNS := &corev1.Namespace{}
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, gotNS))).To(BeTrue())
}

// TestReconcile_TimeoutWhenClusterNeverAvailable verifies that when the cluster
// never becomes available within the backstop, the install is abandoned with a
// message about the cluster wait rather than an install timeout (the install
// never started).
func TestReconcile_TimeoutWhenClusterNeverAvailable(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Still waiting for the cluster past the backstop, and the cluster is still
	// not available.
	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkFailing("cluster", "WaitingForCluster", time.Now().Add(-clusterAvailableTimeout-time.Minute))
	cv := createTestClusterVersionUnavailable()

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	_, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())

	updated := &operatorv1.Network{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).ToNot(BeNil())
	g.Expect(cond.Reason).To(Equal("ClusterNotAvailable"))
	g.Expect(cond.Message).To(Equal("Cluster did not become available within 90 minutes. Will not retry."))
}

func TestReconcile_TimeoutDoesNotDeleteUnownedNamespace(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// The operator never installed, but the namespace pre-existed the installation
	// (no CNO ownership marker). Teardown must remove the OLM resources but leave
	// the namespace in place.
	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkTimedOut("cluster", "InstallingOperator")
	cv := createTestClusterVersionAvailableSince(time.Now().Add(-installTimeout - time.Minute))
	sub := createTestSubscription()
	og := createTestOperatorGroup()
	ns := createTestNamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv, sub, og, ns).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	_, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())

	// The OLM resources should be gone.
	gotSub := createTestSubscription()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub))).To(BeTrue())
	// The pre-existing namespace must be left in place.
	gotNS := &corev1.Namespace{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, gotNS)).To(Succeed())
}

func TestReconcile_TimeoutRollsBackEvenWhenOperatorInstalled(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Even when the operator installed (CRD present, CSV Succeeded) and only the
	// FlowCollector phase timed out, the CNO-created OLM resources are torn down so
	// the install is left in a clean state rather than a partial one.
	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkTimedOut("cluster", "InstallingOperator")
	cv := createTestClusterVersionAvailableSince(time.Now().Add(-installTimeout - time.Minute))
	crd := createTestCRD("flowcollectors.flows.netobserv.io")
	csv := createTestCSV("network-observability-operator.v1.12.2", "Succeeded")
	sub := createTestSubscription()
	og := createTestOperatorGroup()
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv, crd, csv, sub, og, ns).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	_, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())

	updated := &operatorv1.Network{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	for _, c := range updated.Status.Conditions {
		if c.Type == NetworkObservabilityInstalledByCNO {
			g.Expect(c.Reason).To(Equal("FlowCollectorCreateFailed"))
		}
	}

	// The CNO-created OLM resources, CSV and namespace should all be gone.
	gotSub := createTestSubscription()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub))).To(BeTrue())
	gotOG := createTestOperatorGroup()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotOG))).To(BeTrue())
	gotCSV := createTestCSV("network-observability-operator.v1.12.2", "")
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: gotCSV.GetName(), Namespace: OperatorNamespace}, gotCSV))).To(BeTrue())
	gotNS := &corev1.Namespace{}
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, gotNS))).To(BeTrue())
}

func TestHandleInstallTimeout_SkipsWhenAlreadyTimedOut(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Already terminal: handleInstallTimeout must not tear anything down again.
	operatorNetwork := createTestOperatorNetworkTimedOut("cluster", "OperatorInstallFailed")
	sub := createTestSubscription()

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(operatorNetwork, sub).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	g.Expect(r.handleInstallTimeout(t.Context())).To(Succeed())

	// Subscription must still be present.
	gotSub := createTestSubscription()
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub)).To(Succeed())
}

// TestReconcile_TimeoutRetriesRollbackAfterFailure verifies that a teardown that
// fails once is retried on a later reconcile rather than being abandoned, which
// would leave the OLM resources churning for good.
func TestReconcile_TimeoutRetriesRollbackAfterFailure(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetworkTimedOut("cluster", "InstallingOperator")
	cv := createTestClusterVersionAvailableSince(time.Now().Add(-installTimeout - time.Minute))
	sub := createTestSubscription()
	og := createTestOperatorGroup()
	csv := createTestCSV("network-observability-operator.v1.12.2", "Succeeded")
	ns := createTestCNONamespace(OperatorNamespace)

	deleteAttempts := 0
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, cv, sub, og, csv, ns).
		WithStatusSubresource(&operatorv1.Network{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				deleteAttempts++
				if deleteAttempts == 1 {
					return errors.NewServiceUnavailable("transient API error")
				}
				return c.Delete(ctx, obj, opts...)
			},
		}).
		Build()

	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}
	req := reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}}

	// First reconcile: teardown fails, so it must requeue and not latch terminal.
	result, err := r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(requeueInterval))

	updated := &operatorv1.Network{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).ToNot(BeNil())
	g.Expect(cond.Reason).To(Equal("RollbackFailed"))

	// The Subscription must survive the failed teardown.
	gotSub := createTestSubscription()
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub)).To(Succeed())

	// Second reconcile: teardown succeeds, so it latches terminal and removes resources.
	_, err = r.Reconcile(t.Context(), req)
	g.Expect(err).NotTo(HaveOccurred())

	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond = findNetObservCondition(updated)
	g.Expect(cond).ToNot(BeNil())
	g.Expect(cond.Reason).To(Equal("OperatorInstallFailed"))

	gotSub = createTestSubscription()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotSub))).To(BeTrue())
	gotOG := createTestOperatorGroup()
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, gotOG))).To(BeTrue())
	gotNS := &corev1.Namespace{}
	g.Expect(errors.IsNotFound(client.Get(t.Context(), types.NamespacedName{Name: OperatorNamespace}, gotNS))).To(BeTrue())
}

// findNetObservCondition returns the NetworkObservabilityInstalledByCNO condition, or nil.
func findNetObservCondition(network *operatorv1.Network) *operatorv1.OperatorCondition {
	for i := range network.Status.Conditions {
		if network.Status.Conditions[i].Type == NetworkObservabilityInstalledByCNO {
			return &network.Status.Conditions[i]
		}
	}
	return nil
}

func TestHasInstallTimedOut(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	longAgo := time.Now().Add(-installTimeout - time.Minute)
	recent := time.Now().Add(-time.Minute)
	pastBackstop := time.Now().Add(-clusterAvailableTimeout - time.Minute)

	tests := []struct {
		name    string
		network *operatorv1.Network
		cv      *configv1.ClusterVersion
		want    bool
	}{
		{
			name:    "already marked timed out",
			network: createTestOperatorNetworkFailing("cluster", "OperatorInstallFailed", recent),
			want:    true,
		},
		{
			name:    "condition not False, install healthy",
			network: createTestOperatorNetworkWithInstalledCondition("cluster"),
			want:    false,
		},
		{
			name:    "cluster available long enough, install clock exceeded",
			network: createTestOperatorNetworkFailing("cluster", "InstallingOperator", longAgo),
			cv:      createTestClusterVersionAvailableSince(longAgo),
			want:    true,
		},
		{
			name:    "cluster only recently available, install clock not exceeded",
			network: createTestOperatorNetworkFailing("cluster", "InstallingOperator", longAgo),
			cv:      createTestClusterVersionAvailableSince(recent),
			want:    false,
		},
		{
			name:    "cluster up long ago but install just started (day 2)",
			network: createTestOperatorNetworkFailing("cluster", "InstallingOperator", recent),
			cv:      createTestClusterVersionAvailableSince(longAgo),
			want:    false,
		},
		{
			name:    "cluster not yet available, backstop not reached",
			network: createTestOperatorNetworkFailing("cluster", "InstallingOperator", longAgo),
			cv:      createTestClusterVersionUnavailable(),
			want:    false,
		},
		{
			name:    "ClusterVersion unreadable, backstop reached",
			network: createTestOperatorNetworkFailing("cluster", "InstallingOperator", pastBackstop),
			want:    true,
		},
		{
			name:    "re-evaluatable reason stale past backstop, never times out",
			network: createTestOperatorNetworkFailing("cluster", "NoAction", pastBackstop),
			want:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.network)
			if tc.cv != nil {
				builder = builder.WithObjects(tc.cv)
			}
			r := &ReconcileObservability{client: builder.Build()}
			g.Expect(r.hasInstallTimedOut(t.Context())).To(Equal(tc.want))
		})
	}
}

func newSetConditionReconciler(t *testing.T, operatorNetwork *operatorv1.Network) *ReconcileObservability {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}
	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(operatorNetwork).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()
	return &ReconcileObservability{client: client}
}

// TestSetCondition_ResetsTimestampStartingInstall verifies that transitioning from a
// non-install re-evaluatable reason (e.g. NoAction) with a stale timestamp into an
// install-attempt reason stamps LastTransitionTime fresh, so hasInstallTimedOut's
// backstop does not immediately roll back a newly started install.
func TestSetCondition_ResetsTimestampStartingInstall(t *testing.T) {
	g := NewGomegaWithT(t)

	stale := time.Now().Add(-clusterAvailableTimeout - time.Minute)
	r := newSetConditionReconciler(t, createTestOperatorNetworkFailing("cluster", "NoAction", stale))

	err := r.setNetworkObservabilityCondition(t.Context(), operatorv1.ConditionFalse, "WaitingForCluster", "Waiting for the cluster to be available")
	g.Expect(err).NotTo(HaveOccurred())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("WaitingForCluster"))
	g.Expect(cond.LastTransitionTime.Time).To(BeTemporally("~", time.Now(), time.Minute))
}

// TestSetCondition_PreservesTimestampBetweenInstallReasons verifies that transitioning
// between install-attempt reasons keeps LastTransitionTime, which the install clock and
// backstop rely on to bound the total attempt.
func TestSetCondition_PreservesTimestampBetweenInstallReasons(t *testing.T) {
	g := NewGomegaWithT(t)

	since := time.Now().Add(-10 * time.Minute)
	r := newSetConditionReconciler(t, createTestOperatorNetworkFailing("cluster", "WaitingForCluster", since))

	err := r.setNetworkObservabilityCondition(t.Context(), operatorv1.ConditionFalse, "InstallingOperator", "Installing Network Observability Operator")
	g.Expect(err).NotTo(HaveOccurred())

	updated := &operatorv1.Network{}
	g.Expect(r.client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Reason).To(Equal("InstallingOperator"))
	g.Expect(cond.LastTransitionTime.Time).To(BeTemporally("~", since, time.Second))
}

// Catalog override tests
//
// The override exists so a test cluster can install an unreleased Network
// Observability build (for example from the Network Observability CI) instead of
// the released operator. Unset, it must reproduce the shipped behavior exactly.

// repoRoot is where bindata/ lives, relative to this package.
const repoRoot = "../../.."

// realManifest returns the path to a shipped bindata/observability manifest.
func realManifest(name string) string {
	return filepath.Join(repoRoot, "bindata", "observability", name)
}

// TEMPORARY: the defaults install the latest CI build from netobserv main
// rather than the released operator. Reverted along with the constants.
func TestNewCatalogConfig_DefaultsToCIBuild(t *testing.T) {
	g := NewGomegaWithT(t)

	t.Setenv(EnvNetObservCatalogImage, "")
	t.Setenv(EnvNetObservCatalogSource, "")
	t.Setenv(EnvNetObservSubscriptionChannel, "")

	c := newCatalogConfig()
	g.Expect(c.Image).To(Equal("quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main"))
	g.Expect(c.Source).To(Equal("netobserv-dev-catalog"))
	g.Expect(c.Channel).To(Equal("latest"))
	// The default source must not be one of the cluster's own catalogs, or CNO
	// would overwrite it when it creates the CatalogSource.
	g.Expect(c.validate()).To(Succeed())
	g.Expect(sharedCatalogSources.Has(c.Source)).To(BeFalse())
}

func TestNewCatalogConfig_ReadsOverrides(t *testing.T) {
	g := NewGomegaWithT(t)

	const image = "quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main"
	t.Setenv(EnvNetObservCatalogImage, image)
	t.Setenv(EnvNetObservCatalogSource, "netobserv-dev-catalog")
	t.Setenv(EnvNetObservSubscriptionChannel, "latest")

	c := newCatalogConfig()
	g.Expect(c.Image).To(Equal(image))
	g.Expect(c.Source).To(Equal("netobserv-dev-catalog"))
	g.Expect(c.Channel).To(Equal("latest"))
	g.Expect(c.validate()).To(Succeed())
}

// A catalog image pointed at one of the cluster's own CatalogSources would have
// CNO overwrite it, breaking every other operator on the cluster.
func TestCatalogConfig_ValidateRejectsSharedCatalogSource(t *testing.T) {
	for _, source := range []string{"redhat-operators", "certified-operators", "community-operators", "redhat-marketplace"} {
		t.Run(source, func(t *testing.T) {
			g := NewGomegaWithT(t)
			c := catalogConfig{Image: "quay.io/example/catalog:v1", Source: source}
			err := c.validate()
			g.Expect(err).To(HaveOccurred(), "a catalog image over a shared CatalogSource must be rejected")
			g.Expect(err.Error()).To(ContainSubstring(EnvNetObservCatalogSource))
		})
	}
}

func TestCatalogConfig_ValidateAcceptsOwnCatalogSource(t *testing.T) {
	g := NewGomegaWithT(t)

	c := catalogConfig{Image: "quay.io/example/catalog:v1", Source: "my-dev-catalog"}
	g.Expect(c.validate()).To(Succeed())
}

// TEMPORARY: with nothing overridden the manifest renders the CI build's
// coordinates. Reverted along with the constants.
func TestRenderOperatorManifest_Defaults(t *testing.T) {
	g := NewGomegaWithT(t)

	objs, err := render.RenderTemplate(realManifest("07-observability-operator.yaml"), catalogConfig{}.renderData())
	g.Expect(err).NotTo(HaveOccurred(), "the shipped operator manifest must render with the default catalog config")

	sub := findObjectOfKind(objs, "Subscription")
	g.Expect(sub).NotTo(BeNil(), "rendered manifest should contain a Subscription")
	g.Expect(nestedString(t, sub, "spec", "source")).To(Equal("netobserv-dev-catalog"))
	g.Expect(nestedString(t, sub, "spec", "channel")).To(Equal("latest"))
	g.Expect(nestedString(t, sub, "spec", "name")).To(Equal("netobserv-operator"))
	g.Expect(nestedString(t, sub, "spec", "sourceNamespace")).To(Equal(CatalogSourceNamespace))

	// No CatalogSource is part of the operator manifest.
	g.Expect(findObjectOfKind(objs, "CatalogSource")).To(BeNil())
}

func TestRenderOperatorManifest_Overridden(t *testing.T) {
	g := NewGomegaWithT(t)

	c := catalogConfig{
		Image:   "quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main",
		Source:  "netobserv-dev-catalog",
		Channel: "latest",
	}

	objs, err := render.RenderTemplate(realManifest("07-observability-operator.yaml"), c.renderData())
	g.Expect(err).NotTo(HaveOccurred())

	sub := findObjectOfKind(objs, "Subscription")
	g.Expect(sub).NotTo(BeNil())
	g.Expect(nestedString(t, sub, "spec", "source")).To(Equal("netobserv-dev-catalog"))
	g.Expect(nestedString(t, sub, "spec", "channel")).To(Equal("latest"))
	// The package name is identical upstream and downstream, so it never changes.
	g.Expect(nestedString(t, sub, "spec", "name")).To(Equal("netobserv-operator"))
}

func TestRenderCatalogSourceManifest(t *testing.T) {
	g := NewGomegaWithT(t)

	c := catalogConfig{
		Image:   "quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main",
		Source:  "netobserv-dev-catalog",
		Channel: "latest",
	}

	objs, err := render.RenderTemplate(realManifest("06-catalog-source.yaml"), c.renderData())
	g.Expect(err).NotTo(HaveOccurred(), "the shipped CatalogSource manifest must render")
	g.Expect(objs).To(HaveLen(1))

	cs := objs[0]
	g.Expect(cs.GetKind()).To(Equal("CatalogSource"))
	g.Expect(cs.GetName()).To(Equal("netobserv-dev-catalog"))
	g.Expect(cs.GetNamespace()).To(Equal(CatalogSourceNamespace))
	g.Expect(nestedString(t, cs, "spec", "image")).To(Equal(c.Image))
	g.Expect(nestedString(t, cs, "spec", "sourceType")).To(Equal("grpc"))
}

// TEMPORARY: with the CI build defaulted, an install with no configuration at
// all creates the dev CatalogSource and subscribes to it. Reverted along with
// the constants, which restores the "skips the CatalogSource by default" case.
func TestInstallNetObservOperator_AppliesCIBuildByDefault(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	origOperatorYAML := OperatorYAML
	OperatorYAML = realManifest("07-observability-operator.yaml")
	defer func() { OperatorYAML = origOperatorYAML }()
	origCatalogYAML := CatalogSourceYAML
	CatalogSourceYAML = realManifest("06-catalog-source.yaml")
	defer func() { CatalogSourceYAML = origCatalogYAML }()

	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	// No catalog field set: the zero value resolves to the defaults.
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	g.Expect(r.installNetObservOperator(t.Context())).To(Succeed())

	cs := &unstructured.Unstructured{}
	cs.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "CatalogSource"})
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "netobserv-dev-catalog", Namespace: CatalogSourceNamespace}, cs)).To(Succeed())
	g.Expect(nestedString(t, cs, "spec", "image")).
		To(Equal("quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main"))

	sub := &unstructured.Unstructured{}
	sub.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "Subscription"})
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, sub)).To(Succeed())
	g.Expect(nestedString(t, sub, "spec", "source")).To(Equal("netobserv-dev-catalog"))
	g.Expect(nestedString(t, sub, "spec", "channel")).To(Equal("latest"))
}

func TestInstallNetObservOperator_AppliesCatalogSourceWhenOverridden(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	origOperatorYAML := OperatorYAML
	OperatorYAML = realManifest("07-observability-operator.yaml")
	defer func() { OperatorYAML = origOperatorYAML }()
	origCatalogYAML := CatalogSourceYAML
	CatalogSourceYAML = realManifest("06-catalog-source.yaml")
	defer func() { CatalogSourceYAML = origCatalogYAML }()

	c := catalogConfig{
		Image:   "quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main",
		Source:  "netobserv-dev-catalog",
		Channel: "latest",
	}

	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate(), catalog: c}

	g.Expect(r.installNetObservOperator(t.Context())).To(Succeed())

	cs := &unstructured.Unstructured{}
	cs.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "CatalogSource"})
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "netobserv-dev-catalog", Namespace: CatalogSourceNamespace}, cs)).To(Succeed())
	g.Expect(nestedString(t, cs, "spec", "image")).To(Equal(c.Image))

	// And the Subscription points at it.
	sub := &unstructured.Unstructured{}
	sub.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "Subscription"})
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: OperatorName, Namespace: OperatorNamespace}, sub)).To(Succeed())
	g.Expect(nestedString(t, sub, "spec", "source")).To(Equal("netobserv-dev-catalog"))
	g.Expect(nestedString(t, sub, "spec", "channel")).To(Equal("latest"))
}

// An invalid override must stop the install rather than clobber a shared catalog.
func TestReconcile_InvalidCatalogConfigBlocksInstall(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := configv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add configv1 to scheme: %v", err)
	}
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}
	if err := operatorv1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add operatorv1 to scheme: %v", err)
	}

	// Rendering must never be reached, so leave the manifests pointing at nothing.
	origOperatorYAML := OperatorYAML
	OperatorYAML = filepath.Join(t.TempDir(), "does-not-exist.yaml")
	defer func() { OperatorYAML = origOperatorYAML }()

	network := createTestNetwork("cluster", "InstallAndEnable")
	operatorNetwork := createTestOperatorNetwork("cluster")
	infra := createTestInfrastructure(configv1.HighlyAvailableTopologyMode)
	cv := createTestClusterVersionAvailableSince(time.Now())

	client := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(network, operatorNetwork, infra, cv).
		WithStatusSubresource(&operatorv1.Network{}).
		Build()

	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
		// Image set but source left at the default: rejected.
		catalog: catalogConfig{Image: "quay.io/example/catalog:v1", Source: "redhat-operators", Channel: "latest"},
	}

	_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "cluster"}})
	g.Expect(err).NotTo(HaveOccurred())

	updated := &operatorv1.Network{}
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: "cluster"}, updated)).To(Succeed())
	cond := findNetObservCondition(updated)
	g.Expect(cond).NotTo(BeNil())
	g.Expect(cond.Status).To(Equal(operatorv1.ConditionFalse))
	g.Expect(cond.Reason).To(Equal(reasonInvalidCatalogConfig))
	g.Expect(cond.Message).To(ContainSubstring(EnvNetObservCatalogSource))
}

func TestTeardownNetObservOperator_DeletesCNOCreatedCatalogSource(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	cs := createTestCatalogSource("netobserv-dev-catalog")
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cs, ns).Build()
	r := &ReconcileObservability{
		client:      client,
		featureGate: createEnabledFeatureGate(),
		catalog: catalogConfig{
			Image:   "quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main",
			Source:  "netobserv-dev-catalog",
			Channel: "latest",
		},
	}

	g.Expect(r.teardownNetObservOperator(t.Context())).To(Succeed())

	got := createTestCatalogSource("netobserv-dev-catalog")
	err := client.Get(t.Context(), types.NamespacedName{Name: got.GetName(), Namespace: got.GetNamespace()}, got)
	g.Expect(errors.IsNotFound(err)).To(BeTrue(), "the CatalogSource CNO created should be deleted")
}

// Without an override the Subscription resolved against a CatalogSource CNO
// never created, and that other operators depend on. Teardown must leave it.
func TestTeardownNetObservOperator_LeavesSharedCatalogSource(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	cs := createTestCatalogSource("redhat-operators")
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cs, ns).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	g.Expect(r.teardownNetObservOperator(t.Context())).To(Succeed())

	got := createTestCatalogSource("redhat-operators")
	g.Expect(client.Get(t.Context(), types.NamespacedName{Name: got.GetName(), Namespace: got.GetNamespace()}, got)).
		To(Succeed(), "the cluster's shared CatalogSource must not be deleted")
}

// Rollback of a CI build has to find its CSV, which uses a different name
// prefix from the released operator's.
func TestTeardownNetObservOperator_DeletesUpstreamCSV(t *testing.T) {
	g := NewGomegaWithT(t)

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("Failed to add corev1 to scheme: %v", err)
	}

	csv := createTestCSV("netobserv-operator.v0.0.0-sha-main", "Installing")
	ns := createTestCNONamespace(OperatorNamespace)

	client := fake.NewClientBuilder().WithScheme(scheme).WithObjects(csv, ns).Build()
	r := &ReconcileObservability{client: client, featureGate: createEnabledFeatureGate()}

	g.Expect(r.teardownNetObservOperator(t.Context())).To(Succeed())

	got := createTestCSV("netobserv-operator.v0.0.0-sha-main", "")
	err := client.Get(t.Context(), types.NamespacedName{Name: got.GetName(), Namespace: OperatorNamespace}, got)
	g.Expect(errors.IsNotFound(err)).To(BeTrue())
}

func TestIsNetObservCSV(t *testing.T) {
	g := NewGomegaWithT(t)

	for name, want := range map[string]bool{
		"network-observability-operator.v1.12.1": true,
		"netobserv-operator.v0.0.0-sha-main":     true,
		"netobserv-operator.v2.0.3-community":    true,
		"some-other-operator.v1.0.0":             false,
		"":                                       false,
	} {
		g.Expect(isNetObservCSV(name)).To(Equal(want), "isNetObservCSV(%q)", name)
	}
}

func createTestCatalogSource(name string) *unstructured.Unstructured {
	cs := &unstructured.Unstructured{}
	cs.SetGroupVersionKind(schema.GroupVersionKind{Group: "operators.coreos.com", Version: "v1alpha1", Kind: "CatalogSource"})
	cs.SetName(name)
	cs.SetNamespace(CatalogSourceNamespace)
	return cs
}

func findObjectOfKind(objs []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	for _, obj := range objs {
		if obj.GetKind() == kind {
			return obj
		}
	}
	return nil
}

func nestedString(t *testing.T, obj *unstructured.Unstructured, fields ...string) string {
	t.Helper()
	v, found, err := unstructured.NestedString(obj.Object, fields...)
	if err != nil {
		t.Fatalf("reading %v from %s %s: %v", fields, obj.GetKind(), obj.GetName(), err)
	}
	if !found {
		t.Fatalf("%v not set on %s %s", fields, obj.GetKind(), obj.GetName())
	}
	return v
}
