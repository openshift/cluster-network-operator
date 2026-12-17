package operconfig

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/names"
	"github.com/openshift/cluster-network-operator/pkg/network"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic/dynamicinformer"
	k8scache "k8s.io/client-go/tools/cache"
	"k8s.io/component-base/metrics"
	"k8s.io/component-base/metrics/legacyregistry"
	"k8s.io/klog/v2"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
)

// The BGP VIP bridge consumes the FRR V5 FRRNodeState status contract:
// fresh, valid, identity-matching applied proof for every independently
// expected master, plus the steady-state session inventory. BOTH come
// from the same current bgp-vip FRRConfiguration snapshot: the peers the
// CR renders and the identity being proved are read from one cached
// object, so an edited BGPVIPConfig changes neither until CNO publishes
// the new CR. The facts are published on CNO's existing authenticated
// metrics endpoint (the openshift_network_operator_ipsec_state
// precedent); the alerting logic lives in the PrometheusRule rendered
// from bindata/network/frr-k8s/alert-rules.yaml, so proof expiry is
// enforced at query time and works even when no watch event arrives.

// bgpVIPBridgeGauges are registered on the legacy registry served by
// the operator's authenticated metrics endpoint and scraped through the
// existing network-operator ServiceMonitor. All gauges are Reset()-then-
// set on every evaluation (the ipsec pattern): anything not verified in
// this pass is withdrawn, so an absent series is never mistaken for a
// positive fact.
var (
	bgpVIPExpectedSessionsGauge = metrics.NewGaugeVec(&metrics.GaugeOpts{
		Namespace: "openshift_network_operator",
		Name:      "bgp_vip_expected_sessions",
		Help: "Constant 1 for every session an independently expected control-plane node must establish in steady state " +
			"(the peers the current bgp-vip FRRConfiguration renders), labeled by node, peer and the peer's address family. " +
			"Empty when BGP VIP management is disabled.",
	}, []string{"node", "peer", "family"})
	bgpVIPProofReadyGauge = metrics.NewGaugeVec(&metrics.GaugeOpts{
		Namespace: "openshift_network_operator",
		Name:      "bgp_vip_proof_ready",
		Help: "1 when the node's published FRRNodeState proof is valid, matches the current bgp-vip FRRConfiguration " +
			"identity (UID and generation), and was fresh at the last evaluation; 0 or absent otherwise. " +
			"Absent, invalid, expired and future-dated evidence never count as ready.",
	}, []string{"node"})
	bgpVIPProbeTimestampGauge = metrics.NewGaugeVec(&metrics.GaugeOpts{
		Namespace: "openshift_network_operator",
		Name:      "bgp_vip_probe_timestamp",
		Help: "Unix seconds of the node's last published FRRNodeState probe time. Alerting compares this against query " +
			"time so proof expiry works even when no watch event arrives.",
	}, []string{"node"})
	bgpVIPProofInfoGauge = metrics.NewGaugeVec(&metrics.GaugeOpts{
		Namespace: "openshift_network_operator",
		Name:      "bgp_vip_proof_info",
		Help: "Constant 1 labeled by node, the readiness verdict reason, and the current and applied bgp-vip " +
			"identities. Reasons: ok, missing, invalid-proof, stale, future-dated, identity-mismatch.",
	}, []string{"node", "reason", "current_uid", "current_generation", "applied_uid", "applied_generation"})
)

func init() {
	legacyregistry.MustRegister(
		bgpVIPExpectedSessionsGauge,
		bgpVIPProofReadyGauge,
		bgpVIPProbeTimestampGauge,
		bgpVIPProofInfoGauge,
	)
}

// bgpVIPBridge holds the informer-driven caches the collector reads.
// FRRNodeState heartbeat updates flow through the informer handlers
// below and ONLY refresh the gauges - they enqueue nothing, keeping the
// bounded FRR heartbeats (one status write per node per interval) off
// the full network reconciliation path.
type bgpVIPBridge struct {
	client         cnoclient.Client
	nodeCache      crcache.Cache
	nodeStates     k8scache.SharedIndexInformer
	configurations k8scache.SharedIndexInformer

	// mu serializes Update: the watch handlers can fire concurrently
	// on different informer goroutines, and a scrape must never observe
	// a half-reset gauge set.
	mu sync.Mutex
}

func newBGPVIPBridge(client cnoclient.Client, nodeCache crcache.Cache) *bgpVIPBridge {
	return &bgpVIPBridge{
		client:    client,
		nodeCache: nodeCache,
	}
}

// start wires the frr-k8s informers OUT OF BAND: the frr-k8s CRDs do
// not exist when the operator boots - the operator's own reconciliation
// renders them - so these watches must never join a startup sync
// barrier. Registering them through AddCustomInformer (or through
// c.Watch, whose SyncingSource also blocks controller start) deadlocks
// the operator against its own rendering: the informers can never sync
// before the CRDs exist, and the CRDs cannot exist before the operator
// loop runs. Instead the informers are registered with
// AddCustomInformerWithoutSyncBarrier: they run under the client
// lifecycle, retry their list/watch until the CRDs appear, and then
// drive the gauge refresh through the event handlers below. Until they
// sync, Update publishes nothing: an unusable watch means no evidence,
// and no evidence means no proof (fail closed).
//
// The FRRConfiguration informer watches only the bgp-vip object CNO
// renders; the FRRNodeState informer watches the cluster-scoped
// per-node states. The handlers enqueue NOTHING - the bounded FRR
// heartbeats (one status write per node per interval) refresh the
// metrics without triggering a network re-render.
func (b *bgpVIPBridge) start() error {
	nodeStates := dynamicinformer.NewFilteredDynamicInformer(
		b.client.Default().Dynamic(),
		network.FRRNodeStateGVR,
		metav1.NamespaceAll,
		0, // don't resync: heartbeat events fire the handler directly
		k8scache.Indexers{},
		nil,
	).Informer()
	b.nodeStates = nodeStates

	configurations := dynamicinformer.NewFilteredDynamicInformer(
		b.client.Default().Dynamic(),
		network.FRRConfigurationGVR,
		names.FRRK8sNamespace,
		0,
		k8scache.Indexers{},
		func(opts *metav1.ListOptions) {
			// Only the object CNO renders: identity changes of other
			// sources (EVPN, MetalLB) do not refresh the bridge.
			opts.FieldSelector = "metadata.name=" + network.FRRConfigurationName()
		},
	).Informer()
	b.configurations = configurations

	refresh := k8scache.ResourceEventHandlerFuncs{
		AddFunc:    func(_ interface{}) { b.Update(context.Background()) },
		UpdateFunc: func(_, _ interface{}) { b.Update(context.Background()) },
		DeleteFunc: func(_ interface{}) { b.Update(context.Background()) },
	}
	if _, err := nodeStates.AddEventHandler(refresh); err != nil {
		return fmt.Errorf("failed to watch FRRNodeStates: %w", err)
	}
	if _, err := configurations.AddEventHandler(refresh); err != nil {
		return fmt.Errorf("failed to watch the bgp-vip FRRConfiguration: %w", err)
	}

	// Both informers join the client lifecycle (started with the
	// operator's context, stopped with it) but NOT the startup sync
	// barrier. The CRDs ship behind the same feature gate as the
	// BGPVIPConfig watch that guards this whole block, so on clusters
	// without the feature they simply never see resources.
	b.client.Default().AddCustomInformerWithoutSyncBarrier(nodeStates)
	b.client.Default().AddCustomInformerWithoutSyncBarrier(configurations)
	return nil
}

// Update re-evaluates the bridge and republishes the gauges. Fails
// closed: unusable watches (not synced yet - the CRDs may not exist
// until the operator's own reconciliation renders them) and any failure
// reading the expected inventory (nodes or the current FRRConfiguration
// snapshot) withdraw every series rather than publishing a partial
// expectation the alert could act on.
func (b *bgpVIPBridge) Update(ctx context.Context) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.nodeStates == nil || b.configurations == nil ||
		!b.nodeStates.HasSynced() || !b.configurations.HasSynced() {
		// Proof unavailable until the watches are usable.
		resetBGPVIPGauges()
		return
	}

	nodes := &corev1.NodeList{}
	if err := b.nodeCache.List(ctx, nodes); err != nil {
		klog.Warningf("BGP VIP bridge: failed to list nodes: %v", err)
		resetBGPVIPGauges()
		return
	}
	snapshot, err := b.currentSnapshot()
	if err != nil {
		klog.Warningf("BGP VIP bridge: %v", err)
		resetBGPVIPGauges()
		return
	}
	publishBGPVIPGauges(network.ExpectedMasters(nodes), snapshot, b.nodeStatesFromStore(), time.Now())
}

// currentSnapshot reads the one current bgp-vip FRRConfiguration from
// the informer cache and parses both its identity and its rendered
// peers as a single snapshot.
func (b *bgpVIPBridge) currentSnapshot() (network.FRRConfigurationSnapshot, error) {
	for _, obj := range b.configurations.GetStore().List() {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok || u.GetName() != network.FRRConfigurationName() {
			continue
		}
		snapshot, err := network.ParseFRRConfigurationSnapshot(u)
		if err != nil {
			return network.FRRConfigurationSnapshot{}, fmt.Errorf("failed to parse the bgp-vip FRRConfiguration: %w", err)
		}
		return snapshot, nil
	}
	return network.FRRConfigurationSnapshot{}, fmt.Errorf("the bgp-vip FRRConfiguration has not been observed yet")
}

// nodeStatesFromStore parses every cached FRRNodeState. A node whose
// state fails to parse is left out of the map, which the evaluator
// reports as missing evidence - fail closed per node.
func (b *bgpVIPBridge) nodeStatesFromStore() map[string]*network.FRRNodeStateStatusLite {
	states := map[string]*network.FRRNodeStateStatusLite{}
	for _, obj := range b.nodeStates.GetStore().List() {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		status, err := network.ParseFRRNodeStateStatus(u)
		if err != nil {
			klog.Warningf("BGP VIP bridge: failed to parse FRRNodeState %s: %v", u.GetName(), err)
			continue
		}
		states[u.GetName()] = status
	}
	return states
}

// resetBGPVIPGauges withdraws every bridge series: with the expected
// inventory unreadable there is nothing an alert may act on.
func resetBGPVIPGauges() {
	bgpVIPExpectedSessionsGauge.Reset()
	bgpVIPProofReadyGauge.Reset()
	bgpVIPProbeTimestampGauge.Reset()
	bgpVIPProofInfoGauge.Reset()
}

// publishBGPVIPGauges republishes the full gauge set from one snapshot:
// the expected sessions the snapshot's peers define on the masters, and
// the proof verdicts against the snapshot's identity. Reset first, so
// anything not verified in this pass is withdrawn.
func publishBGPVIPGauges(
	masters []string,
	snapshot network.FRRConfigurationSnapshot,
	states map[string]*network.FRRNodeStateStatusLite,
	now time.Time,
) {
	resetBGPVIPGauges()

	for _, session := range network.ExpectedSessions(masters, snapshot.Peers) {
		bgpVIPExpectedSessionsGauge.WithLabelValues(session.Node, session.Peer, session.Family).Set(1)
	}

	for _, st := range network.EvaluateBGPVIPProof(snapshot.Identity, masters, states, now) {
		ready := 0.0
		if st.Ready {
			ready = 1
		}
		bgpVIPProofReadyGauge.WithLabelValues(st.Node).Set(ready)
		if !st.ProbeTime.IsZero() {
			bgpVIPProbeTimestampGauge.WithLabelValues(st.Node).Set(float64(st.ProbeTime.Unix()))
		}
		appliedUID, appliedGeneration := appliedIdentity(states[st.Node])
		bgpVIPProofInfoGauge.WithLabelValues(
			st.Node, st.Reason,
			st.CurrentUID, strconv.FormatInt(st.CurrentGeneration, 10),
			appliedUID, strconv.FormatInt(appliedGeneration, 10),
		).Set(1)
	}
}

// appliedIdentity returns the bgp-vip revision the node last applied,
// for the proof_info gauge's cross-check labels.
func appliedIdentity(status *network.FRRNodeStateStatusLite) (string, int64) {
	if status == nil {
		return "", 0
	}
	for _, rev := range status.AppliedRevisions {
		if rev.Namespace == names.FRRK8sNamespace && rev.Name == network.FRRConfigurationName() {
			return rev.UID, rev.Generation
		}
	}
	return "", 0
}
