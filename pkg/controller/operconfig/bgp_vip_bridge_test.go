package operconfig

import (
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/openshift/cluster-network-operator/pkg/network"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/component-base/metrics"
	"k8s.io/component-base/metrics/testutil"
)

// gaugeValue reads the current value of one gauge series.
func gaugeValue(t *testing.T, g metrics.GaugeMetric) float64 {
	t.Helper()
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		t.Fatalf("failed to read gauge: %v", err)
	}
	return m.GetGauge().GetValue()
}

// assertGaugeEmpty asserts the gauge currently exposes no series at all:
// everything not verified in the current pass must be withdrawn.
func assertGaugeEmpty(t *testing.T, g *metrics.GaugeVec, name string) {
	t.Helper()
	if err := testutil.CollectAndCompare(g, strings.NewReader(""), name); err != nil {
		t.Fatalf("expected gauge %s to be empty: %v", name, err)
	}
}

// snapshotFixture is the current bgp-vip FRRConfiguration snapshot: the
// single object both the expected peers and the proved identity come from.
func snapshotFixture() network.FRRConfigurationSnapshot {
	return network.FRRConfigurationSnapshot{
		Identity: network.FRRConfigurationIdentity{UID: "uid-AAA", Generation: 3},
		Peers:    []string{"192.168.111.1", "fd2e:6f44:5dd8:c956::1"},
	}
}

func bridgeStates(now time.Time) map[string]*network.FRRNodeStateStatusLite {
	proving := func(uid string, gen int64) *network.FRRNodeStateStatusLite {
		return &network.FRRNodeStateStatusLite{
			AppliedRevisions: []network.AppliedRevision{{
				Namespace: "openshift-frr-k8s", Name: "bgp-vip", UID: uid, Generation: gen,
			}},
			CurrentProofValid: true,
			ProbeTime:         metav1.NewTime(now.Add(-30 * time.Second)),
		}
	}
	return map[string]*network.FRRNodeStateStatusLite{
		"master-0": proving("uid-AAA", 3),
		"master-1": proving("uid-AAA", 3),
	}
}

var publishNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func TestPublishBGPVIPGauges(t *testing.T) {
	g := NewWithT(t)
	masters := []string{"master-0", "master-1"}
	states := bridgeStates(publishNow)

	publishBGPVIPGauges(masters, snapshotFixture(), states, publishNow)

	// The expected inventory follows the SNAPSHOT only: the exact peers
	// the rendered FRRConfiguration carries. A BGPVIPConfig edit is
	// invisible until CNO publishes the new CR - expectations and the
	// proved identity can never come from different generations.
	g.Expect(gaugeValue(t, bgpVIPExpectedSessionsGauge.WithLabelValues("master-0", "192.168.111.1", "ipv4"))).To(Equal(1.0))
	g.Expect(gaugeValue(t, bgpVIPExpectedSessionsGauge.WithLabelValues("master-0", "fd2e:6f44:5dd8:c956::1", "ipv6"))).To(Equal(1.0))
	g.Expect(gaugeValue(t, bgpVIPExpectedSessionsGauge.WithLabelValues("master-1", "192.168.111.1", "ipv4"))).To(Equal(1.0))

	// Fresh, valid, identity-matching proof publishes ready.
	g.Expect(gaugeValue(t, bgpVIPProofReadyGauge.WithLabelValues("master-0"))).To(Equal(1.0))
	g.Expect(gaugeValue(t, bgpVIPProofReadyGauge.WithLabelValues("master-1"))).To(Equal(1.0))
	g.Expect(gaugeValue(t, bgpVIPProbeTimestampGauge.WithLabelValues("master-0"))).
		To(Equal(float64(states["master-0"].ProbeTime.Unix())))

	// Re-render with a NEW snapshot: peers and identity flip together,
	// and the old-proof states stop matching until the nodes reapply.
	newSnapshot := network.FRRConfigurationSnapshot{
		Identity: network.FRRConfigurationIdentity{UID: "uid-BBB", Generation: 4},
		Peers:    []string{"10.0.0.7"},
	}
	publishBGPVIPGauges(masters, newSnapshot, states, publishNow)
	g.Expect(gaugeValue(t, bgpVIPExpectedSessionsGauge.WithLabelValues("master-0", "10.0.0.7", "ipv4"))).To(Equal(1.0))
	// The old peers' series are gone: the complete expected set is
	// exactly the new snapshot's inventory.
	g.Expect(testutil.CollectAndCompare(bgpVIPExpectedSessionsGauge,
		strings.NewReader(`
# HELP openshift_network_operator_bgp_vip_expected_sessions [ALPHA] Constant 1 for every session an independently expected control-plane node must establish in steady state (the peers the current bgp-vip FRRConfiguration renders), labeled by node, peer and the peer's address family. Empty when BGP VIP management is disabled.
# TYPE openshift_network_operator_bgp_vip_expected_sessions gauge
openshift_network_operator_bgp_vip_expected_sessions{family="ipv4",node="master-0",peer="10.0.0.7"} 1
openshift_network_operator_bgp_vip_expected_sessions{family="ipv4",node="master-1",peer="10.0.0.7"} 1
`), "openshift_network_operator_bgp_vip_expected_sessions")).To(Succeed())
	// uid-AAA/gen-3 states no longer match uid-BBB/gen-4.
	g.Expect(gaugeValue(t, bgpVIPProofReadyGauge.WithLabelValues("master-0"))).To(Equal(0.0))
	g.Expect(gaugeValue(t, bgpVIPProofInfoGauge.WithLabelValues("master-0", "identity-mismatch",
		"uid-BBB", "4", "uid-AAA", "3"))).To(Equal(1.0))
}

func TestPublishBGPVIPGaugesFailClosed(t *testing.T) {
	g := NewWithT(t)
	// Publish something first, then verify the reset path withdraws
	// everything: a failed expected-inventory read must leave NO series
	// behind that an alert could mistake for an expectation.
	publishBGPVIPGauges([]string{"master-0"}, snapshotFixture(), bridgeStates(publishNow), publishNow)
	resetBGPVIPGauges()
	assertGaugeEmpty(t, bgpVIPExpectedSessionsGauge, "openshift_network_operator_bgp_vip_expected_sessions")
	assertGaugeEmpty(t, bgpVIPProofReadyGauge, "openshift_network_operator_bgp_vip_proof_ready")
	assertGaugeEmpty(t, bgpVIPProbeTimestampGauge, "openshift_network_operator_bgp_vip_probe_timestamp")
	assertGaugeEmpty(t, bgpVIPProofInfoGauge, "openshift_network_operator_bgp_vip_proof_info")

	// Republish and confirm the reset did not break subsequent updates.
	publishBGPVIPGauges([]string{"master-0"}, snapshotFixture(), bridgeStates(publishNow), publishNow)
	g.Expect(gaugeValue(t, bgpVIPProofReadyGauge.WithLabelValues("master-0"))).To(Equal(1.0))
}
