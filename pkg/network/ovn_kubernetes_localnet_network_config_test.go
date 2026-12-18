package network

import (
	"testing"

	. "github.com/onsi/gomega"
	"github.com/openshift/cluster-network-operator/pkg/bootstrap"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

// TestRenderLocalnetNetworkConfigSchema checks that the CUDN localnet schema
// exposes the network configuration that OVN-Kubernetes serves to KubeVirt
// VMs through its DHCP responder (gateways, DNS, routes, NTP).
func TestRenderLocalnetNetworkConfigSchema(t *testing.T) {
	g := NewGomegaWithT(t)
	config := OVNKubernetesConfig.DeepCopy()
	fillDefaults(&config.Spec, nil)
	bootstrapResult := fakeBootstrapResult()
	bootstrapResult.OVN = bootstrap.OVNBootstrapResult{
		ControlPlaneReplicaCount: 3,
		OVNKubernetesConfig: &bootstrap.OVNConfigBoostrapResult{
			DpuHostModeLabel:          OVNNodeSelectorDefaultDPUHost,
			DpuModeLabel:              OVNNodeSelectorDefaultDPU,
			SmartNicModeLabel:         OVNNodeSelectorDefaultSmartNIC,
			DpuNodeLeaseRenewInterval: DPUNodeLeaseRenewIntervalDefault,
			DpuNodeLeaseDuration:      DPUNodeLeaseDurationDefault,
			HyperShiftConfig:          &bootstrap.OVNHyperShiftBootstrapResult{},
		},
	}
	objs, _, err := renderOVNKubernetes(&config.Spec, bootstrapResult, manifestDirOvn, getDefaultFeatureGates())
	g.Expect(err).NotTo(HaveOccurred())

	cudn := mustFindRenderedObj[apiextensionsv1.CustomResourceDefinition](t, objs, "CustomResourceDefinition", "clusteruserdefinednetworks.k8s.ovn.org")
	g.Expect(cudn.Spec.Versions).To(HaveLen(1))
	localnet := cudn.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["network"].Properties["localnet"]

	rules := func(s apiextensionsv1.JSONSchemaProps) []string {
		var out []string
		for _, v := range s.XValidations {
			out = append(out, v.Rule)
		}
		return out
	}

	gateways := localnet.Properties["gateways"]
	g.Expect(gateways.Type).To(Equal("array"))
	g.Expect(gateways.MinItems).To(Equal(new(int64(1))))
	g.Expect(gateways.MaxItems).To(Equal(new(int64(2))))
	g.Expect(gateways.Items.Schema.MaxLength).To(Equal(new(int64(45))))
	g.Expect(rules(*gateways.Items.Schema)).To(ConsistOf("isIP(self)"))
	g.Expect(rules(gateways)).To(ConsistOf(
		"size(self) != 2 || !isIP(self[0]) || !isIP(self[1]) || ip(self[0]).family() != ip(self[1]).family()"),
		"dual-stack gateways must be from different IP families")

	dnsServers := localnet.Properties["dnsServers"]
	g.Expect(dnsServers.MaxItems).To(Equal(new(int64(16))))
	g.Expect(dnsServers.XListType).To(Equal(new("atomic")))
	g.Expect(rules(*dnsServers.Items.Schema)).To(ConsistOf("isIP(self)"))

	routes := localnet.Properties["routes"]
	g.Expect(routes.MaxItems).To(Equal(new(int64(100))))
	g.Expect(routes.XListType).To(Equal(new("atomic")))
	route := routes.Items.Schema
	g.Expect(route.Required).To(ConsistOf("prefix", "nexthop"))
	g.Expect(rules(route.Properties["prefix"])).To(ConsistOf("isCIDR(self)"))
	g.Expect(rules(route.Properties["nexthop"])).To(ConsistOf("isIP(self)"))

	searchDomains := localnet.Properties["searchDomains"]
	g.Expect(searchDomains.Type).To(Equal("array"))
	g.Expect(searchDomains.XListType).To(Equal(new("atomic")))
	g.Expect(localnet.Properties["ntp"].Type).To(Equal("string"))
}
