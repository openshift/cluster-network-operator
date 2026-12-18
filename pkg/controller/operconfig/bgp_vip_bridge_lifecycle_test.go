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
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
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
}

func (g *gatedLists) list(action clienttesting.Action) (bool, runtime.Object, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.open {
		gr := schema.GroupResource{Group: "frrk8s.metallb.io", Resource: action.GetResource().Resource}
		return true, nil, apierrors.NewNotFound(gr, "")
	}
	return true, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*g.config}}, nil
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

func bgpVIPConfigObject(peers ...string) *unstructured.Unstructured {
	neighbors := make([]any, 0, len(peers))
	for _, p := range peers {
		neighbors = append(neighbors, map[string]any{"address": p, "asn": int64(64513)})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "frrk8s.metallb.io/v1beta1",
		"kind":       "FRRConfiguration",
		"metadata": map[string]any{
			"name":       "bgp-vip",
			"namespace":  "openshift-frr-k8s",
			"uid":        "uid-AAA",
			"generation": int64(3),
		},
		"spec": map[string]any{
			"bgp": map[string]any{
				"routers": []any{map[string]any{
					"asn":       int64(64512),
					"neighbors": neighbors,
				}},
			},
		},
	}}
}

// TestBGPVIPBridgeOutOfBandWatches is the bootstrap-deadlock regression:
// the frr-k8s CRDs do not exist when CNO starts - CNO itself renders
// them - so the bridge's informer must never join any startup sync
// barrier (neither the client's nor the controller's). With the CRDs
// absent the bridge must start cleanly and keep expectations withdrawn;
// once the resources appear the informer must sync and publish.
func TestBGPVIPBridgeOutOfBandWatches(t *testing.T) {
	g := NewWithT(t)

	c := fake.NewFakeClient()
	inner := c.Default().(*fake.FakeClusterClient)
	dc := inner.Dynamic().(*dynamicfake.FakeDynamicClient)

	gated := &gatedLists{config: bgpVIPConfigObject("192.168.111.1", "fd2e:6f44:5dd8:c956::1")}
	dc.PrependReactor("list", "frrconfigurations", gated.list)
	dc.PrependWatchReactor("*", func(_ clienttesting.Action) (bool, watch.Interface, error) {
		return true, watch.NewFake(), nil
	})

	nodes := &corev1.NodeList{Items: []corev1.Node{masterNode("master-0"), masterNode("master-1"), masterNode("master-2")}}
	bridge := newBGPVIPBridge(c, fakeNodeCache{nodes: nodes})

	// Absent CRDs at startup: the bridge must wire up without any
	// controller and without blocking on the missing resources.
	g.Expect(bridge.start()).To(Succeed())

	// The informer must be registered out-of-band: never through the
	// barrier API.
	g.Expect(inner.AddedInformers()).To(BeEmpty(),
		"the bridge must not register its informer with the startup sync barrier")
	informers := inner.AddedNoSyncBarrierInformers()
	g.Expect(informers).To(HaveLen(1))

	// Run the informer the way the client lifecycle would.
	stop := make(chan struct{})
	defer close(stop)
	go informers[0].Run(stop)

	// Fail closed while the CRDs are absent: no expectations.
	bridge.Update(context.Background())
	if got := inventorySnapshot(t); len(got) != 0 {
		t.Fatalf("expected empty inventory while CRDs are absent, got %v", got)
	}

	// Later availability: the CRDs appear; the informer syncs and the
	// bridge publishes the expected inventory for every master/peer.
	gated.Open()
	want := snapshotKeys(t, network.ExpectedSessions(
		[]string{"master-0", "master-1", "master-2"},
		[]string{"192.168.111.1", "fd2e:6f44:5dd8:c956::1"}))
	g.Eventually(func() bool {
		bridge.Update(context.Background())
		return equalSets(inventorySnapshot(t), want)
	}, 15*time.Second, 500*time.Millisecond).Should(BeTrue(),
		"the bridge did not publish after the CRDs became available")
}
