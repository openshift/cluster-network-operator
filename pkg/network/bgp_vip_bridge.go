package network

import (
	"fmt"
	"net"
	"sort"
	"time"

	"github.com/openshift/cluster-network-operator/pkg/names"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GVRs for the frr-k8s resources the BGP VIP bridge reads. openshift
// client-go has no typed clients for them, so both go through the
// dynamic client, like BGPVIPConfig.
var (
	FRRNodeStateGVR = schema.GroupVersionResource{
		Group:    "frrk8s.metallb.io",
		Version:  "v1beta1",
		Resource: "frrnodestates",
	}
	FRRConfigurationGVR = schema.GroupVersionResource{
		Group:    "frrk8s.metallb.io",
		Version:  "v1beta1",
		Resource: "frrconfigurations",
	}
)

// bgpVIPFRRConfigurationName is the FRRConfiguration CNO renders from the
// BGPVIPConfig; its object identity is the "current" side of the bridge.
const bgpVIPFRRConfigurationName = "bgp-vip"

// MaxProbeAge is the reader-side freshness bound matching the FRR V5
// contract (reloader.MaxProbeAge, 5 x 60s heartbeat): evidence probed
// older than this is unknown, not valid. The alert rule enforces the
// same bound at query time so expiry works even when no watch event
// arrives and even if CNO itself stops publishing.
const MaxProbeAge = 5 * time.Minute

// FRRNodeStateStatusLite is the non-secret slice of FRRNodeState.status
// the bridge consumes (the FRR V5 contract): the applied identities, the
// current-proof flag and the probe timestamp. It mirrors
// frrk8s.metallb.io/v1beta1 FRRNodeStateStatus without a typed client.
type FRRNodeStateStatusLite struct {
	AppliedRevisions  []AppliedRevision
	CurrentProofValid bool
	ProbeTime         metav1.Time
}

// AppliedRevision identifies the exact FRRConfiguration object revision
// whose configuration the last successful reload applied on a node. The
// json tags mirror the FRR V5 CRD schema; the unstructured converter
// requires them to map the dynamic client's decoded status.
type AppliedRevision struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Generation int64  `json:"generation"`
}

// FRRConfigurationIdentity is the "current" side of the bridge: the
// object identity of the FRRConfiguration CNO renders from BGPVIPConfig.
type FRRConfigurationIdentity struct {
	UID        string
	Generation int64
}

// FRRConfigurationSnapshot is the single-object view of the rendered
// bgp-vip FRRConfiguration: the identity being proved AND the expected
// session inventory, read from one cached object so the two can never
// come from different revisions of the configuration. Until CNO
// publishes a new FRRConfiguration, an edited BGPVIPConfig changes
// neither the peers nor the proved identity.
type FRRConfigurationSnapshot struct {
	Identity FRRConfigurationIdentity
	// Peers are the neighbor addresses the CR renders (one per
	// defaultPeer): the steady-state expected inventory, deduplicated
	// and sorted.
	Peers []string
}

// ParseFRRConfigurationSnapshot extracts the identity and the expected
// peer addresses from one FRRConfiguration. A structural problem (wrong
// kind, unreadable spec, a neighbor without an address) is an error so
// the caller can fail closed; no routers or neighbors at all is a valid
// empty expectation, not an error.
func ParseFRRConfigurationSnapshot(obj *unstructured.Unstructured) (FRRConfigurationSnapshot, error) {
	if obj == nil {
		return FRRConfigurationSnapshot{}, fmt.Errorf("nil FRRConfiguration")
	}
	if obj.GetKind() != "FRRConfiguration" {
		return FRRConfigurationSnapshot{}, fmt.Errorf("expected FRRConfiguration, got %s", obj.GetKind())
	}
	out := FRRConfigurationSnapshot{
		Identity: FRRConfigurationIdentity{UID: string(obj.GetUID()), Generation: obj.GetGeneration()},
	}
	routers, found, err := unstructured.NestedSlice(obj.Object, "spec", "bgp", "routers")
	if err != nil {
		return FRRConfigurationSnapshot{}, fmt.Errorf("failed to read spec.bgp.routers: %w", err)
	}
	if !found {
		return out, nil
	}
	seen := map[string]bool{}
	for i, rawRouter := range routers {
		router, ok := rawRouter.(map[string]any)
		if !ok {
			return FRRConfigurationSnapshot{}, fmt.Errorf("spec.bgp.routers[%d] is not an object", i)
		}
		neighbors, found, err := unstructured.NestedSlice(router, "neighbors")
		if err != nil {
			return FRRConfigurationSnapshot{}, fmt.Errorf("failed to read spec.bgp.routers[%d].neighbors: %w", i, err)
		}
		if !found {
			continue
		}
		for j, rawNeighbor := range neighbors {
			neighbor, ok := rawNeighbor.(map[string]any)
			if !ok {
				return FRRConfigurationSnapshot{}, fmt.Errorf("spec.bgp.routers[%d].neighbors[%d] is not an object", i, j)
			}
			address, found, err := unstructured.NestedString(neighbor, "address")
			if err != nil {
				return FRRConfigurationSnapshot{}, fmt.Errorf("failed to read spec.bgp.routers[%d].neighbors[%d].address: %w", i, j, err)
			}
			if !found || address == "" {
				return FRRConfigurationSnapshot{}, fmt.Errorf("spec.bgp.routers[%d].neighbors[%d] has no address", i, j)
			}
			if !seen[address] {
				seen[address] = true
				out.Peers = append(out.Peers, address)
			}
		}
	}
	sort.Strings(out.Peers)
	return out, nil
}

// ParseFRRNodeStateStatus extracts the bridge-relevant status fields from
// an unstructured FRRNodeState. Unknown or absent fields decode to their
// zero values (the boot state): no revisions, no proof, never probed.
func ParseFRRNodeStateStatus(obj *unstructured.Unstructured) (*FRRNodeStateStatusLite, error) {
	if obj == nil {
		return nil, fmt.Errorf("nil FRRNodeState")
	}
	if obj.GetKind() != "FRRNodeState" {
		return nil, fmt.Errorf("expected FRRNodeState, got %s", obj.GetKind())
	}
	out := &FRRNodeStateStatusLite{}
	revisions, found, err := unstructured.NestedSlice(obj.Object, "status", "appliedRevisions")
	if err != nil {
		return nil, fmt.Errorf("failed to read status.appliedRevisions: %w", err)
	}
	if found {
		for i, raw := range revisions {
			entry, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("appliedRevisions[%d] is not an object", i)
			}
			// FromUnstructured normalizes JSON numerics (the dynamic
			// client decodes generation as float64) and matches the
			// lowercase CRD field names case-insensitively.
			rev := AppliedRevision{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(entry, &rev); err != nil {
				return nil, fmt.Errorf("appliedRevisions[%d]: %w", i, err)
			}
			out.AppliedRevisions = append(out.AppliedRevisions, rev)
		}
	}
	valid, found, err := unstructured.NestedBool(obj.Object, "status", "currentProofValid")
	if err != nil {
		return nil, fmt.Errorf("failed to read status.currentProofValid: %w", err)
	}
	if found {
		out.CurrentProofValid = valid
	}
	probeTime, found, err := unstructured.NestedString(obj.Object, "status", "probeTime")
	if err != nil {
		return nil, fmt.Errorf("failed to read status.probeTime: %w", err)
	}
	if found && probeTime != "" {
		if err := out.ProbeTime.UnmarshalQueryParameter(probeTime); err != nil {
			return nil, fmt.Errorf("failed to parse status.probeTime %q: %w", probeTime, err)
		}
	}
	return out, nil
}

// ExpectedSession is one session an expected master must establish in
// steady state: the peer and the address family its IP determines. The
// steady-state configuration is what the bgp-vip FRRConfiguration
// renders from the BGPVIPConfig defaultPeers; hostOverrides reach only
// the boot peers file and are replaced at the CR handoff, so they do not
// participate in the steady-state expectation.
type ExpectedSession struct {
	Node   string
	Peer   string
	Family string
}

// BGPFamily returns the address family of the peer address.
func BGPFamily(peer string) string {
	if net.ParseIP(peer).To4() != nil {
		return "ipv4"
	}
	return "ipv6"
}

// ExpectedSessions derives the per-master expected-session inventory
// from the peer addresses of the current bgp-vip FRRConfiguration
// snapshot: every expected master is expected to establish a session
// with every rendered peer, family determined by the peer address.
// Sorted for deterministic serialization.
func ExpectedSessions(masters []string, peerAddresses []string) []ExpectedSession {
	out := make([]ExpectedSession, 0, len(masters)*len(peerAddresses))
	for _, node := range masters {
		for _, peer := range peerAddresses {
			if net.ParseIP(peer) == nil {
				continue
			}
			out = append(out, ExpectedSession{
				Node:   node,
				Peer:   peer,
				Family: BGPFamily(peer),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Node != out[j].Node {
			return out[i].Node < out[j].Node
		}
		return out[i].Peer < out[j].Peer
	})
	return out
}

// ProofState is the readiness verdict for one expected master, for
// publication as metrics and alert evaluation.
type ProofState struct {
	Node string
	// Ready is true only when the node published FRRNodeState evidence
	// that is valid, current (identity match) and fresh (not expired,
	// not future-dated). Absent, invalid, stale and mismatched evidence
	// are never ready.
	Ready bool
	// Reason for diagnostics: ok, missing, invalid-proof, stale,
	// future-dated, identity-mismatch.
	Reason string
	// ProbeTime of the node's evidence (zero when the state is missing).
	ProbeTime metav1.Time
	// CurrentIdentity reported for cross-checking in the alert rule.
	CurrentUID        string
	CurrentGeneration int64
}

// EvaluateBGPVIPProof matches the current bgp-vip FRRConfiguration
// identity against each expected master's published proof. It is pure:
// the caller supplies the state map (keyed by node name) read from the
// informer cache, the expected-master set, and the evaluation time.
//
// A node is ready only when its FRRNodeState exists, carries
// currentProofValid, its applied bgp-vip revision matches the current
// UID AND generation (a delete-and-recreate with a repeated generation
// fails the UID match), and its probe timestamp is fresh: within
// MaxProbeAge of now and not in the future. Everything else - missing
// state, invalid proof, expired or future-dated evidence, identity
// mismatch - must not count as ready.
func EvaluateBGPVIPProof(
	current FRRConfigurationIdentity,
	expectedMasters []string,
	states map[string]*FRRNodeStateStatusLite,
	now time.Time,
) []ProofState {
	out := make([]ProofState, 0, len(expectedMasters))
	nodes := append([]string(nil), expectedMasters...)
	sort.Strings(nodes)
	for _, node := range nodes {
		state := ProofState{
			Node:              node,
			CurrentUID:        current.UID,
			CurrentGeneration: current.Generation,
		}
		status, ok := states[node]
		if !ok {
			state.Reason = "missing"
			out = append(out, state)
			continue
		}
		state.ProbeTime = status.ProbeTime
		switch {
		case !status.CurrentProofValid:
			state.Reason = "invalid-proof"
		case status.ProbeTime.IsZero():
			state.Reason = "missing"
		case status.ProbeTime.After(now):
			state.Reason = "future-dated"
		case now.Sub(status.ProbeTime.Time) >= MaxProbeAge:
			state.Reason = "stale"
		case !hasAppliedRevision(status.AppliedRevisions, names.FRRK8sNamespace, bgpVIPFRRConfigurationName, current):
			state.Reason = "identity-mismatch"
		default:
			state.Ready = true
			state.Reason = "ok"
		}
		out = append(out, state)
	}
	return out
}

// hasAppliedRevision reports whether the node's last successful reload
// applied the exact object revision CNO currently expects. UID AND
// generation must both match: a delete-and-recreate of the bgp-vip
// FRRConfiguration repeats the generation but not the UID.
func hasAppliedRevision(revisions []AppliedRevision, namespace, name string, current FRRConfigurationIdentity) bool {
	for _, rev := range revisions {
		if rev.Namespace == namespace && rev.Name == name &&
			rev.UID == current.UID && rev.Generation == current.Generation {
			return true
		}
	}
	return false
}

// BGPVIPBridgeObjects lists the cluster-scoped object GVRs the bridge
// reads, for informer registration. The FRRConfiguration is namespace
// scoped (openshift-frr-k8s).
func BGPVIPBridgeObjects() (nodeStates, configurations schema.GroupVersionResource) {
	return FRRNodeStateGVR, FRRConfigurationGVR
}

// FRRConfigurationName is the name of the FRRConfiguration CNO renders
// from BGPVIPConfig.
func FRRConfigurationName() string {
	return bgpVIPFRRConfigurationName
}

// MasterRoleLabel matches the frr-k8s-master-monitor DaemonSet's
// nodeSelector: the set of independently expected proof publishers. The
// control-plane role label is PRESENT-but-EMPTY on OpenShift nodes
// (node-role.kubernetes.io/master: ""), so membership must be checked by
// key presence, never by value.
const MasterRoleLabel = "node-role.kubernetes.io/master"

// ExpectedMasters returns the sorted names of the control-plane nodes:
// the inventory the bridge independently expects to publish applied
// proof. It is derived from node labels only - never from surviving
// FRRNodeState samples - so a silent node stays expected and a departed
// node's stale evidence stays irrelevant.
func ExpectedMasters(nodes *corev1.NodeList) []string {
	var out []string
	for i := range nodes.Items {
		if _, ok := nodes.Items[i].Labels[MasterRoleLabel]; ok {
			out = append(out, nodes.Items[i].Name)
		}
	}
	sort.Strings(out)
	return out
}
