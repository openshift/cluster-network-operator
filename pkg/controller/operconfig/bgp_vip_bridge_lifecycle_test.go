package operconfig

import (
	"context"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/openshift/cluster-network-operator/pkg/client/fake"
	"github.com/openshift/cluster-network-operator/pkg/network"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/component-base/metrics"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	dto "github.com/prometheus/client_model/go"
)

// fakeNodeCache is a crcache.Cache whose List returns a fixed NodeList.
type fakeNodeCache struct {
	crcache.Cache
	nodes *corev1.NodeList
}

func (f fakeNodeCache) List(_ context.Context, list crclient.ObjectList, _ ...crclient.ListOption) error {
	out, ok := list.(*corev1.NodeList)
	if !ok {
		return apierrors.NewBadRequest("unexpected list type")
	}
	*out = *f.nodes
	return nil
}

// gatedLists simulates the frr-k8s CRDs being absent at startup and
// appearing later: list calls fail with NotFound until Open() flips.
type gatedLists struct {
	mu     sync.Mutex
	open   bool
	config *unstructured.Unstructured
	states []unstructured.Unstructured
}

func (g *gatedLists) list(action clienttesting.Action, items []unstructured.Unstructured) (bool, runtime.Object, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.open {
		gr := schema.GroupResource{Group: "frrk8s.metallb.io", Resource: action.GetResource().Resource}
		return true, nil, apierrors.NewNotFound(gr, "")
	}
	return true, &unstructured.UnstructuredList{Items: items}, nil
}

func (g *gatedLists) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = true
}

func masterNode(name string) corev1.Node {
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name:   name,
		Labels: map[string]string{network.MasterRoleLabel: ""},
	}}
}

func proofNodeState(name, uid string, gen int64, now time.Time) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "frrk8s.metallb.io/v1beta1",
		"kind":       "FRRNodeState",
		"metadata":   map[string]any{"name": name},
		"status": map[string]any{
			"appliedRevisions": []any{map[string]any{
				"namespace": "openshift-frr-k8s", "name": "bgp-vip",
				"uid": uid, "generation": float64(gen),
			}},
			"currentProofValid": true,
			"probeTime":         now.UTC().Format(time.RFC3339),
		},
	}}
}

func bgpVIPConfigObject(uid string, gen int64) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "frrk8s.metallb.io/v1beta1",
		"kind":       "FRRConfiguration",
		"metadata": map[string]any{
			"name":       "bgp-vip",
			"namespace":  "openshift-frr-k8s",
			"uid":        uid,
			"generation": gen,
		},
		"spec": map[string]any{
			"bgp": map[string]any{
				"routers": []any{map[string]any{
					"asn": int64(64512),
					"neighbors": []any{
						map[string]any{"address": "192.168.111.1", "asn": int64(64513)},
						map[string]any{"address": "fd2e:6f44:5dd8:c956::1", "asn": int64(64513)},
					},
				}},
			},
		},
	}}
}

// gaugeSeriesValue returns the gauge's value for the given label set and
// whether the series exists.
func gaugeSeriesValue(gauge *metrics.GaugeVec, labels ...string) (float64, bool) {
	g, err := gauge.GetMetricWithLabelValues(labels...)
	if err != nil {
		return 0, false
	}
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		return 0, false
	}
	return m.GetGauge().GetValue(), true
}

// TestBGPVIPBridgeOutOfBandWatches is the bootstrap-deadlock regression:
// the frr-k8s CRDs do not exist when CNO starts - CNO itself renders
// them - so the bridge's informers must never join any startup sync
// barrier (neither the client's nor the controller's). With the CRDs
// absent the bridge must start cleanly and keep proof unavailable;
// once the resources appear the informers must sync and publish.
func TestBGPVIPBridgeOutOfBandWatches(t *testing.T) {
	g := NewWithT(t)

	c := fake.NewFakeClient()
	inner := c.Default().(*fake.FakeClusterClient)
	dc := inner.Dynamic().(*dynamicfake.FakeDynamicClient)

	now := time.Now()
	gated := &gatedLists{
		config: bgpVIPConfigObject("uid-AAA", 3),
		states: []unstructured.Unstructured{
			proofNodeState("master-0", "uid-AAA", 3, now),
			proofNodeState("master-1", "uid-AAA", 3, now),
			proofNodeState("master-2", "uid-AAA", 3, now),
		},
	}
	dc.PrependReactor("list", "frrnodestates", func(action clienttesting.Action) (bool, runtime.Object, error) {
		return gated.list(action, gated.states)
	})
	dc.PrependReactor("list", "frrconfigurations", func(action clienttesting.Action) (bool, runtime.Object, error) {
		return gated.list(action, []unstructured.Unstructured{*gated.config})
	})
	dc.PrependWatchReactor("*", func(_ clienttesting.Action) (bool, watch.Interface, error) {
		return true, watch.NewFake(), nil
	})

	nodes := &corev1.NodeList{Items: []corev1.Node{masterNode("master-0"), masterNode("master-1"), masterNode("master-2")}}
	bridge := newBGPVIPBridge(c, fakeNodeCache{nodes: nodes})

	// Absent CRDs at startup: the bridge must wire up without any
	// controller and without blocking on the missing resources.
	g.Expect(bridge.start()).To(Succeed())

	// The informers must be registered out-of-band: never through the
	// barrier API.
	g.Expect(inner.AddedInformers()).To(BeEmpty(),
		"the bridge must not register its informers with the startup sync barrier")
	informers := inner.AddedNoSyncBarrierInformers()
	g.Expect(informers).To(HaveLen(2))

	// Run the informers the way the client lifecycle would.
	stop := make(chan struct{})
	defer close(stop)
	for _, inf := range informers {
		go inf.Run(stop)
	}

	// Fail closed while the CRDs are absent: no proof, no expectations.
	bridge.Update(context.Background())
	assertGaugeEmpty(t, bgpVIPProofReadyGauge, "openshift_network_operator_bgp_vip_proof_ready")
	assertGaugeEmpty(t, bgpVIPExpectedSessionsGauge, "openshift_network_operator_bgp_vip_expected_sessions")

	// Later availability: the CRDs appear; the informers sync and the
	// bridge publishes fresh, identity-matching proof.
	gated.Open()
	g.Eventually(func() bool {
		bridge.Update(context.Background())
		v4, ok := gaugeSeriesValue(bgpVIPExpectedSessionsGauge, "master-0", "192.168.111.1", "ipv4")
		v6, ok2 := gaugeSeriesValue(bgpVIPExpectedSessionsGauge, "master-2", "fd2e:6f44:5dd8:c956::1", "ipv6")
		r0, okr := gaugeSeriesValue(bgpVIPProofReadyGauge, "master-0")
		r1, okr1 := gaugeSeriesValue(bgpVIPProofReadyGauge, "master-1")
		r2, okr2 := gaugeSeriesValue(bgpVIPProofReadyGauge, "master-2")
		return ok && v4 == 1.0 && ok2 && v6 == 1.0 && okr && r0 == 1.0 && okr1 && r1 == 1.0 && okr2 && r2 == 1.0
	}, 15*time.Second, 500*time.Millisecond).Should(BeTrue(),
		"the bridge did not publish after the CRDs became available")
}
