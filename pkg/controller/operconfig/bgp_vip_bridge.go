package operconfig

import (
	"context"
	"fmt"
	"sync"

	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/names"
	"github.com/openshift/cluster-network-operator/pkg/network"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic/dynamicinformer"
	k8scache "k8s.io/client-go/tools/cache"
	"k8s.io/component-base/metrics/legacyregistry"
	"k8s.io/klog/v2"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
)

// The BGP VIP session-loss warning (OPNET-838) is CNO-only: it compares
// the session telemetry of the STOCK frr-k8s collector (explicit up/down
// per observed peer, plus collector health) against the sessions CNO
// expects in steady state - the peers of the bgp-vip FRRConfiguration it
// renders, crossed with the independently expected control-plane nodes.
// It deliberately does NOT claim to know which configuration revision
// FRR applied: a missing peer or scrape means unknown, never down.

const bgpVIPExpectedSessionsHelp = "Constant 1 for every session an independently expected control-plane node must " +
	"establish in steady state (the peers the current bgp-vip FRRConfiguration renders), labeled by node, peer, the " +
	"peer's address family, and the stable identity (hash) of the family's expected-session set. The session-loss " +
	"alert groups by family and set identity, so its hold never spans a peer-set change. Empty when BGP VIP " +
	"management is disabled."

// bgpVIPExpectedInventory publishes the expected-session inventory as
// ONE immutable snapshot per scrape. Every series carries the set's
// stable identity (revision) as a label, and a publish atomically
// replaces the whole snapshot: a scrape either sees the complete old
// set or the complete new one - never a mixed or partial set, and never
// new peers paired with an old identity. The inventory is served from
// the operator's existing authenticated metrics endpoint (the
// ipsec_state precedent) through the existing network-operator
// ServiceMonitor.
type bgpVIPExpectedInventory struct {
	desc *prometheus.Desc

	mu       sync.RWMutex
	snapshot []prometheus.Metric
}

var bgpVIPExpected = newBGPVIPExpectedInventory()

func newBGPVIPExpectedInventory() *bgpVIPExpectedInventory {
	return &bgpVIPExpectedInventory{
		desc: prometheus.NewDesc(
			"openshift_network_operator_bgp_vip_expected_sessions",
			bgpVIPExpectedSessionsHelp,
			[]string{"node", "peer", "family", "revision"}, nil),
	}
}

func init() {
	legacyregistry.RawMustRegister(bgpVIPExpected)
}

// Describe implements prometheus.Collector.
func (c *bgpVIPExpectedInventory) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

// Collect emits exactly one complete snapshot: the slice is read once,
// and publishes swap the whole slice, so a concurrent scrape can never
// observe a half-updated inventory.
func (c *bgpVIPExpectedInventory) Collect(ch chan<- prometheus.Metric) {
	c.mu.RLock()
	snapshot := c.snapshot
	c.mu.RUnlock()
	for _, m := range snapshot {
		ch <- m
	}
}

// publish atomically replaces the inventory. Each series carries the
// identity of the set it belongs to, so the identity travels with the
// peers it describes - a scrape cannot pair a new peer set with an old
// identity, and the hold can never carry over across a set change.
func (c *bgpVIPExpectedInventory) publish(sessions []network.ExpectedSession) {
	revisions := network.ExpectedSetRevisions(sessions)
	snapshot := make([]prometheus.Metric, 0, len(sessions))
	for _, s := range sessions {
		snapshot = append(snapshot, prometheus.MustNewConstMetric(
			c.desc, prometheus.GaugeValue, 1,
			s.Node, s.Peer, s.Family, revisions[s.Family]))
	}
	c.mu.Lock()
	c.snapshot = snapshot
	c.mu.Unlock()
}

// reset withdraws the inventory: with the expected set unreadable there
// is nothing an alert may act on.
func (c *bgpVIPExpectedInventory) reset() {
	c.mu.Lock()
	c.snapshot = nil
	c.mu.Unlock()
}

// bgpVIPBridge publishes the expected-session inventory from one cached
// FRRConfiguration snapshot.
type bgpVIPBridge struct {
	client         cnoclient.Client
	nodeCache      crcache.Cache
	configurations k8scache.SharedIndexInformer

	// mu serializes Update: the watch handler and any concurrent
	// publisher must never interleave evaluations.
	mu sync.Mutex
}

func newBGPVIPBridge(client cnoclient.Client, nodeCache crcache.Cache) *bgpVIPBridge {
	return &bgpVIPBridge{
		client:    client,
		nodeCache: nodeCache,
	}
}

// start wires the frr-k8s informer OUT OF BAND: the frr-k8s CRDs do not
// exist when the operator boots - the operator's own reconciliation
// renders them - so this watch must never join a startup sync barrier.
// Registering it through AddCustomInformer (or through c.Watch, whose
// SyncingSource also blocks controller start) deadlocks the operator
// against its own rendering: the informer can never sync before the CRDs
// exist, and the CRDs cannot exist before the operator loop runs.
// Instead it is registered with AddCustomInformerWithoutSyncBarrier: it
// runs under the client lifecycle, retries its list/watch until the CRDs
// appear, and then drives the inventory refresh through the event
// handlers below. Until it syncs, Update publishes nothing: an unusable
// watch means no expectations (fail closed - the alert cannot fire).
func (b *bgpVIPBridge) start() error {
	configurations := dynamicinformer.NewFilteredDynamicInformer(
		b.client.Default().Dynamic(),
		network.FRRConfigurationGVR,
		names.FRRK8sNamespace,
		0, // don't resync: object events fire the handler directly
		k8scache.Indexers{},
		func(opts *metav1.ListOptions) {
			// Only the object CNO renders: peer-set changes of other
			// sources (EVPN, MetalLB) do not refresh the expectation.
			opts.FieldSelector = "metadata.name=" + network.FRRConfigurationName()
		},
	).Informer()
	b.configurations = configurations

	if _, err := configurations.AddEventHandler(k8scache.ResourceEventHandlerFuncs{
		AddFunc:    func(_ interface{}) { b.Update(context.Background()) },
		UpdateFunc: func(_, _ interface{}) { b.Update(context.Background()) },
		DeleteFunc: func(_ interface{}) { b.Update(context.Background()) },
	}); err != nil {
		return fmt.Errorf("failed to watch the bgp-vip FRRConfiguration: %w", err)
	}

	// The informer joins the client lifecycle (started with the
	// operator's context, stopped with it) but NOT the startup sync
	// barrier. The CRDs ship behind the same feature gate as the
	// BGPVIPConfig watch that guards this whole block, so on clusters
	// without the feature it simply never sees resources.
	b.client.Default().AddCustomInformerWithoutSyncBarrier(configurations)
	return nil
}

// Update republishes the expected-session inventory. Fails closed: an
// unusable watch (not synced yet - the CRDs may not exist until the
// operator's own reconciliation renders them) and any failure reading
// the inventory (nodes or the rendered peer set) withdraw every series
// rather than publishing a partial expectation the alert could act on.
func (b *bgpVIPBridge) Update(ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.configurations == nil || !b.configurations.HasSynced() {
		// Expectations unavailable until the watch is usable.
		bgpVIPExpected.reset()
		return
	}

	nodes := &corev1.NodeList{}
	if err := b.nodeCache.List(ctx, nodes); err != nil {
		klog.Warningf("BGP VIP bridge: failed to list nodes: %v", err)
		bgpVIPExpected.reset()
		return
	}
	peers, err := b.currentPeers()
	if err != nil {
		klog.Warningf("BGP VIP bridge: %v", err)
		bgpVIPExpected.reset()
		return
	}
	bgpVIPExpected.publish(network.ExpectedSessions(network.ExpectedMasters(nodes), peers))
}

// currentPeers reads the rendered neighbor addresses from the informer
// cache - the single snapshot the expectation comes from.
func (b *bgpVIPBridge) currentPeers() ([]string, error) {
	for _, obj := range b.configurations.GetStore().List() {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok || u.GetName() != network.FRRConfigurationName() {
			continue
		}
		peers, err := network.ParseFRRConfigurationPeers(u)
		if err != nil {
			return nil, fmt.Errorf("failed to parse the bgp-vip FRRConfiguration: %w", err)
		}
		return peers, nil
	}
	return nil, fmt.Errorf("the bgp-vip FRRConfiguration has not been observed yet")
}

// publishBGPVIPGauges republishes the full expectation set as one
// atomic snapshot; resetBGPVIPGauges withdraws it.
func publishBGPVIPGauges(masters []string, peers []string) {
	bgpVIPExpected.publish(network.ExpectedSessions(masters, peers))
}

func resetBGPVIPGauges() {
	bgpVIPExpected.reset()
}
