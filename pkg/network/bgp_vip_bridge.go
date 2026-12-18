package network

import (
	"fmt"
	"hash/fnv"
	"net"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GVR of the FRRConfiguration resource the BGP VIP session-loss warning
// reads. openshift client-go has no typed clients for it, so it goes
// through the dynamic client, like BGPVIPConfig.
var FRRConfigurationGVR = schema.GroupVersionResource{
	Group:    "frrk8s.metallb.io",
	Version:  "v1beta1",
	Resource: "frrconfigurations",
}

// bgpVIPFRRConfigurationName is the name of the FRRConfiguration CNO renders
// from BGPVIPConfig; its rendered peer set is the expected-session inventory.
const bgpVIPFRRConfigurationName = "bgp-vip"

// ExpectedSession is one session an expected master must establish in
// steady state: the peer and the address family its IP determines. The
// steady-state configuration is what the bgp-vip FRRConfiguration
// renders from the BGPVIPConfig defaultPeers; hostOverrides reach only
// the boot peers file and are replaced at the CR handoff, so they do
// not participate in the steady-state expectation.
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

// ExpectedSessions derives the per-master expected-session inventory from
// the peer addresses of the current bgp-vip FRRConfiguration: every
// expected master is expected to establish a session with every rendered
// peer, family determined by the peer address. Sorted for deterministic
// serialization.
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

// ExpectedSetRevisions returns a stable identity per address family for
// the given expected-session set: a hash of the family's sorted
// (node, peer) pairs. The identity is carried as the `revision` label of
// the expected-set-info gauge, and the session-loss alert joins it into
// its own labels: when the set changes, the label changes, Prometheus
// resolves the old alert and the new one starts its hold from zero, so
// the warning can never inherit hold time from a different peer set.
// The hash is idempotent - republishing the same set (including across
// operator restarts) yields the same identity - and family-scoped, so an
// IPv4 membership change does not disturb an IPv6 alert.
func ExpectedSetRevisions(sessions []ExpectedSession) map[string]string {
	byFamily := map[string][]string{}
	for _, s := range sessions {
		byFamily[s.Family] = append(byFamily[s.Family], s.Node+"|"+s.Peer)
	}
	out := map[string]string{}
	for family, pairs := range byFamily {
		sort.Strings(pairs)
		h := fnv.New64a()
		h.Write([]byte(strings.Join(pairs, ",")))
		out[family] = strconv.FormatUint(h.Sum64(), 16)
	}
	return out
}

// FRRConfigurationName is the name of the FRRConfiguration CNO renders
// from BGPVIPConfig.
func FRRConfigurationName() string {
	return bgpVIPFRRConfigurationName
}

// MasterRoleLabel matches the frr-k8s-master-monitor DaemonSet's
// nodeSelector: the set of independently expected session publishers. The
// control-plane role label is PRESENT-but-EMPTY on OpenShift nodes
// (node-role.kubernetes.io/master: ""), so membership must be checked by
// key presence, never by value.
const MasterRoleLabel = "node-role.kubernetes.io/master"

// ExpectedMasters returns the sorted names of the control-plane nodes:
// the inventory the warning independently expects to peer. It is derived
// from node labels only - never from surviving session samples - so a
// silent node stays expected and a departed node's stale evidence stays
// irrelevant.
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

// ParseFRRConfigurationPeers extracts the rendered neighbor addresses
// (spec.bgp.routers[].neighbors[].address) from one FRRConfiguration.
// A structural problem (wrong kind, unreadable spec, a neighbor without
// an address) is an error so the caller can fail closed; no routers or
// neighbors at all is a valid empty expectation, not an error.
func ParseFRRConfigurationPeers(obj *unstructured.Unstructured) ([]string, error) {
	if obj == nil {
		return nil, fmt.Errorf("nil FRRConfiguration")
	}
	if obj.GetKind() != "FRRConfiguration" {
		return nil, fmt.Errorf("expected FRRConfiguration, got %s", obj.GetKind())
	}
	routers, found, err := unstructured.NestedSlice(obj.Object, "spec", "bgp", "routers")
	if err != nil {
		return nil, fmt.Errorf("failed to read spec.bgp.routers: %w", err)
	}
	if !found {
		return nil, nil
	}
	var peers []string
	seen := map[string]bool{}
	for i, rawRouter := range routers {
		router, ok := rawRouter.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("spec.bgp.routers[%d] is not an object", i)
		}
		neighbors, found, err := unstructured.NestedSlice(router, "neighbors")
		if err != nil {
			return nil, fmt.Errorf("failed to read spec.bgp.routers[%d].neighbors: %w", i, err)
		}
		if !found {
			continue
		}
		for j, rawNeighbor := range neighbors {
			neighbor, ok := rawNeighbor.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("spec.bgp.routers[%d].neighbors[%d] is not an object", i, j)
			}
			address, found, err := unstructured.NestedString(neighbor, "address")
			if err != nil {
				return nil, fmt.Errorf("failed to read spec.bgp.routers[%d].neighbors[%d].address: %w", i, j, err)
			}
			if !found || address == "" {
				return nil, fmt.Errorf("spec.bgp.routers[%d].neighbors[%d] has no address", i, j)
			}
			if !seen[address] {
				seen[address] = true
				peers = append(peers, address)
			}
		}
	}
	sort.Strings(peers)
	return peers, nil
}
