package network

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/gomega"
	operv1 "github.com/openshift/api/operator/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

var updateGolden = flag.Bool("update-golden", false, "update the golden fixture for the BGP VIP alert rule")

// bgpVIPAlertRuleName identifies the rendered rule object.
const bgpVIPAlertRuleName = "bgp-vip-session-rules"

// renderBGPVIPAlertRule renders the real frr-k8s bindata directory under
// BGP VIP management and returns the PrometheusRule it must contain.
func renderBGPVIPAlertRule(t *testing.T, bgpVIP bool) (*uns.Unstructured, []*uns.Unstructured) {
	g := NewGomegaWithT(t)
	conf := &operv1.NetworkSpec{
		AdditionalRoutingCapabilities: &operv1.AdditionalRoutingCapabilities{
			Providers: []operv1.RoutingCapabilitiesProvider{
				operv1.RoutingCapabilitiesProviderFRR,
			},
		},
	}
	objs, err := renderAdditionalRoutingCapabilities(conf, fakeBootstrapResult(), manifestDir, bgpVIP)
	g.Expect(err).NotTo(HaveOccurred())

	var rule *uns.Unstructured
	for _, obj := range objs {
		if obj.GetKind() == "PrometheusRule" && obj.GetName() == bgpVIPAlertRuleName {
			rule = obj
			break
		}
	}
	return rule, objs
}

// TestRenderBGPVIPAlertRuleGolden extracts the rendered PrometheusRule's
// groups into the promtool fixture
// pkg/network/testdata/bgp-vip-alerts/rules.prom.yml, so the fixture
// cannot drift from bindata/network/frr-k8s/alert-rules.yaml. Regenerate
// with: go test ./pkg/network -run TestRenderBGPVIPAlertRuleGolden -args -update-golden
func TestRenderBGPVIPAlertRuleGolden(t *testing.T) {
	g := NewGomegaWithT(t)

	rule, _ := renderBGPVIPAlertRule(t, true)
	g.Expect(rule).NotTo(BeNil(), "the BGP VIP alert rule must render under BGP VIP management")

	groups, found, err := uns.NestedSlice(rule.Object, "spec", "groups")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue(), "the rendered PrometheusRule must carry spec.groups")

	golden, err := yaml.Marshal(map[string]any{"groups": groups})
	g.Expect(err).NotTo(HaveOccurred())

	goldenPath := filepath.Join("testdata", "bgp-vip-alerts", "rules.prom.yml")
	if *updateGolden {
		g.Expect(os.MkdirAll(filepath.Dir(goldenPath), 0o755)).To(Succeed())
		g.Expect(os.WriteFile(goldenPath, golden, 0o644)).To(Succeed())
		return
	}
	want, err := os.ReadFile(goldenPath)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(string(golden)).To(Equal(string(want)),
		"the promtool fixture drifted from bindata/network/frr-k8s/alert-rules.yaml; regenerate with -update-golden")
}

// TestRenderBGPVIPAlertRuleOff verifies the rule renders ONLY under BGP
// VIP management: with the feature off the gauges are not published and
// a rule that can never fire must not exist.
func TestRenderBGPVIPAlertRuleOff(t *testing.T) {
	g := NewGomegaWithT(t)

	rule, objs := renderBGPVIPAlertRule(t, false)
	g.Expect(rule).To(BeNil(), "no PrometheusRule may render without BGP VIP management")
	for _, obj := range objs {
		g.Expect(obj.GetKind()).NotTo(Equal("PrometheusRule"))
	}
}
