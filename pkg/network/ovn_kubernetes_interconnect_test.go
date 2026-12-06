package network

import (
	"testing"

	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	v1 "k8s.io/api/core/v1"

	"github.com/openshift/cluster-network-operator/pkg/bootstrap"
	cnofake "github.com/openshift/cluster-network-operator/pkg/client/fake"
)

// TestOVNKubeInterconnectFlagProbe asserts that the startup scripts determine
// --enable-interconnect support by probing acceptance, not by grepping --help.
//
// The ovnkube custom help template does not list the feature-flag category, so
// a --help grep misses --enable-interconnect on images that still accept it
// (for example the 4.21.5 ovnkube binary). Post-ovn-kubernetes#6303 binaries
// reject the flag, so the acceptance probe correctly omits it.
func TestOVNKubeInterconnectFlagProbe(t *testing.T) {
	tests := []struct {
		name       string
		hyperShift bool
	}{
		{name: "self-hosted"},
		{name: "hypershift", hyperShift: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGomegaWithT(t)

			crd := OVNKubernetesConfig.DeepCopy()
			config := &crd.Spec
			fillDefaults(config, nil)

			bs := fakeBootstrapResult()
			if tc.hyperShift {
				bs = fakeBootstrapResultWithHyperShift()
			}
			bs.OVN = bootstrap.OVNBootstrapResult{
				ControlPlaneReplicaCount: 3,
				OVNKubernetesConfig: &bootstrap.OVNConfigBoostrapResult{
					HyperShiftConfig: &bootstrap.OVNHyperShiftBootstrapResult{
						Enabled:           tc.hyperShift,
						ClusterID:         "test-cluster-id",
						Namespace:         "test-hc-namespace",
						RunAsUser:         "1001",
						ReleaseImage:      "test-release-image",
						ControlPlaneImage: "test-control-plane-image",
						CAConfigMap:       "test-ca-configmap",
						CAConfigMapKey:    "ca.crt",
					},
				},
			}

			objs, _, err := renderOVNKubernetes(config, bs, manifestDirOvn, cnofake.NewFakeClient(), getDefaultFeatureGates())
			g.Expect(err).NotTo(HaveOccurred())

			nodeCM := mustFindRenderedObj[*v1.ConfigMap](t, objs, "ConfigMap", "ovnkube-script-lib")
			expectAcceptanceProbe(t, nodeCM.Data["ovnkube-lib.sh"])

			containerName := "ovnkube-cluster-manager"
			if tc.hyperShift {
				containerName = "ovnkube-control-plane"
			}
			cpDeployment := mustFindRenderedObj[*appsv1.Deployment](t, objs, "Deployment", "ovnkube-control-plane")
			var cpScript string
			for _, c := range cpDeployment.Spec.Template.Spec.Containers {
				if c.Name == containerName {
					g.Expect(c.Command).To(HaveLen(3), "expected a bash -c <script> command")
					cpScript = c.Command[2]
				}
			}
			g.Expect(cpScript).NotTo(BeEmpty(), "ovnkube-cluster-manager script not found")
			expectAcceptanceProbe(t, cpScript)
		})
	}
}

func expectAcceptanceProbe(t *testing.T, script string) {
	t.Helper()
	g := NewWithT(t)

	g.Expect(script).To(ContainSubstring("/usr/bin/ovnkube --enable-interconnect --help"),
		"the script must probe flag acceptance")
	g.Expect(script).NotTo(ContainSubstring("--help 2>&1 | grep -q -- '--enable-interconnect'"),
		"the script must not infer flag support from --help output")
}
