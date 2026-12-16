package network

import (
	"path/filepath"
	"testing"

	operv1 "github.com/openshift/api/operator/v1"

	. "github.com/onsi/gomega"
	"github.com/openshift/cluster-network-operator/pkg/render"
	rbacv1 "k8s.io/api/rbac/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

var MultusConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

// TestRenderMultus has some simple rendering tests
func TestRenderMultus(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := MultusConfig.DeepCopy()
	config := &crd.Spec
	disabled := true
	config.DisableMultiNetwork = &disabled
	fillDefaults(config, nil)

	// disable Multus
	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "multus")))

	// enable Multus
	enabled := false
	config.DisableMultiNetwork = &enabled
	objs, err = renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "multus")))

	// It's important that the namespace is first
	g.Expect(objs).To(HaveLen(34), "Expected 34 multus related objects")
	g.Expect(objs[0]).To(HaveKubernetesID("CustomResourceDefinition", "", "network-attachment-definitions.k8s.cni.cncf.io"))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("Namespace", "", "openshift-multus")))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("ServiceAccount", "openshift-multus", "multus-ancillary-tools")))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("ClusterRole", "", "multus-ancillary-tools")))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("ClusterRoleBinding", "", "multus-ancillary-tools")))
	var multusRole *uns.Unstructured
	g.Expect(objs).To(ContainElement(HaveKubernetesID("ClusterRole", "", "multus"), &multusRole))
	var role rbacv1.ClusterRole
	g.Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(multusRole.Object, &role)).To(Succeed())
	g.Expect(role.Rules).To(ContainElement(rbacv1.PolicyRule{
		APIGroups: []string{"resource.k8s.io"},
		Resources: []string{"resourceclaims", "resourceclaims/status", "resourceslices"},
		Verbs:     []string{"get", "list"},
	}))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "multus")))
	g.Expect(objs).To(ContainElement(HaveKubernetesID("NetworkPolicy", "openshift-multus", "default-deny")))
}

func TestMultusServiceAccounts(t *testing.T) {
	crd := MultusConfig.DeepCopy()
	config := &crd.Spec
	enabled := false
	config.DisableMultiNetwork = &enabled
	fillDefaults(config, nil)

	for _, tt := range []struct {
		name                string
		nodeIdentityEnabled bool
		account             string
	}{
		{name: "node identity disabled", account: "multus"},
		{name: "node identity enabled", nodeIdentityEnabled: true, account: "multus-node-identity"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGomegaWithT(t)
			bootstrapResult := fakeBootstrapResult()
			bootstrapResult.Infra.NetworkNodeIdentityEnabled = tt.nodeIdentityEnabled

			objs, err := renderMultus(config, bootstrapResult, manifestDir)
			g.Expect(err).NotTo(HaveOccurred())

			daemonSet := findDaemonSet(objs, "openshift-multus", "multus")
			g.Expect(daemonSet).NotTo(BeNil())
			for _, field := range []string{"serviceAccountName", "serviceAccount"} {
				value, found, err := uns.NestedString(daemonSet.Object, "spec", "template", "spec", field)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(found).To(BeTrue(), "%s must be rendered so CNO owns both fields before rollback", field)
				g.Expect(value).To(Equal(tt.account), "%s must reference the selected ServiceAccount", field)
			}

			nodeIdentityAccount := ContainElement(HaveKubernetesID("ServiceAccount", "openshift-multus", "multus-node-identity"))
			if tt.nodeIdentityEnabled {
				g.Expect(objs).To(nodeIdentityAccount)
			} else {
				g.Expect(objs).NotTo(nodeIdentityAccount)
			}
		})
	}
}

func findDaemonSet(objs []*uns.Unstructured, namespace, name string) *uns.Unstructured {
	for _, obj := range objs {
		if obj.GetKind() == "DaemonSet" && obj.GetNamespace() == namespace && obj.GetName() == name {
			return obj
		}
	}
	return nil
}

// TestAllowlistDaemonSetServiceAccount verifies that cni-sysctl-allowlist-ds is using its bespoke service account
func TestAllowlistDaemonSetServiceAccount(t *testing.T) {
	g := NewGomegaWithT(t)

	// Render the allowlist daemonset manifests
	data := render.MakeRenderData()
	data.Data["MultusImage"] = "test-multus-image:latest"
	data.Data["CniSysctlAllowlist"] = "cni-sysctl-allowlist"
	data.Data["ReleaseVersion"] = "test-version"

	objs, err := render.RenderDir(filepath.Join(manifestDir, "allowlist/daemonset"), &data)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).NotTo(BeEmpty())

	// Find the cni-sysctl-allowlist-ds daemonset
	daemonSet := findDaemonSet(objs, "openshift-multus", "cni-sysctl-allowlist-ds")
	g.Expect(daemonSet).NotTo(BeNil(), "cni-sysctl-allowlist-ds daemonset should be rendered")

	// Verify that the serviceAccountName is set to multus-ancillary-tools
	serviceAccount, found, err := uns.NestedString(daemonSet.Object, "spec", "template", "spec", "serviceAccountName")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue(), "serviceAccountName should be set in the daemonset")
	g.Expect(serviceAccount).To(Equal("multus-ancillary-tools"), "daemonset should use multus-ancillary-tools service account")
}
