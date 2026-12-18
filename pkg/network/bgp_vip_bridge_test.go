package network

import (
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestExpectedSessions(t *testing.T) {
	g := NewWithT(t)
	// Peer addresses come from the bgp-vip FRRConfiguration snapshot
	// (spec.bgp.routers[].neighbors[].address), not from BGPVIPConfig.
	addresses := []string{
		"fd2e:6f44:5dd8:c956::1",
		"192.168.111.1",
		"192.168.111.2",
	}
	out := ExpectedSessions([]string{"master-1", "master-0"}, addresses)
	g.Expect(out).To(Equal([]ExpectedSession{
		{Node: "master-0", Peer: "192.168.111.1", Family: "ipv4"},
		{Node: "master-0", Peer: "192.168.111.2", Family: "ipv4"},
		{Node: "master-0", Peer: "fd2e:6f44:5dd8:c956::1", Family: "ipv6"},
		{Node: "master-1", Peer: "192.168.111.1", Family: "ipv4"},
		{Node: "master-1", Peer: "192.168.111.2", Family: "ipv4"},
		{Node: "master-1", Peer: "fd2e:6f44:5dd8:c956::1", Family: "ipv6"},
	}))
	g.Expect(out).To(HaveLen(6))

	// Dual-stack isolation: each session carries exactly one family.
	families := map[string]int{}
	for _, s := range out {
		families[s.Family]++
	}
	g.Expect(families).To(Equal(map[string]int{"ipv4": 4, "ipv6": 2}))
}

func TestParseFRRConfigurationPeers(t *testing.T) {
	g := NewWithT(t)
	obj := &unstructured.Unstructured{Object: map[string]any{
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
				"routers": []any{
					map[string]any{
						"asn": int64(64512),
						"neighbors": []any{
							map[string]any{"address": "fd2e:6f44:5dd8:c956::1", "asn": int64(64513)},
							map[string]any{"address": "192.168.111.1", "asn": int64(64513)},
							// A duplicate address must not double the
							// expected inventory.
							map[string]any{"address": "192.168.111.1", "asn": int64(64513), "port": int64(179)},
						},
					},
				},
			},
		},
	}}
	peers, err := ParseFRRConfigurationPeers(obj)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(peers).To(Equal([]string{"192.168.111.1", "fd2e:6f44:5dd8:c956::1"}))

	// No neighbors is a valid EMPTY expectation, not a read failure.
	empty, err := ParseFRRConfigurationPeers(&unstructured.Unstructured{Object: map[string]any{
		"kind":     "FRRConfiguration",
		"metadata": map[string]any{"name": "bgp-vip"},
		"spec": map[string]any{
			"bgp": map[string]any{"routers": []any{}},
		},
	}})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(empty).To(BeEmpty())

	// Structural problems must fail closed: wrong kind, nil object, or a
	// neighbor without an address is an error, never a partial
	// expectation.
	_, err = ParseFRRConfigurationPeers(&unstructured.Unstructured{Object: map[string]any{
		"kind": "FRRNodeState",
	}})
	g.Expect(err).To(HaveOccurred())

	_, err = ParseFRRConfigurationPeers(nil)
	g.Expect(err).To(HaveOccurred())

	_, err = ParseFRRConfigurationPeers(&unstructured.Unstructured{Object: map[string]any{
		"kind":     "FRRConfiguration",
		"metadata": map[string]any{"name": "bgp-vip"},
		"spec": map[string]any{
			"bgp": map[string]any{
				"routers": []any{
					map[string]any{
						"asn":       int64(64512),
						"neighbors": []any{map[string]any{"asn": int64(64513)}},
					},
				},
			},
		},
	}})
	g.Expect(err).To(HaveOccurred())
}

func TestExpectedMasters(t *testing.T) {
	g := NewWithT(t)
	// The control-plane role label is present-but-EMPTY on OpenShift
	// nodes; membership must be keyed on presence, never on value.
	nodes := &corev1.NodeList{Items: []corev1.Node{
		{ObjectMeta: metav1.ObjectMeta{
			Name:   "master-2",
			Labels: map[string]string{MasterRoleLabel: ""},
		}},
		{ObjectMeta: metav1.ObjectMeta{
			Name:   "worker-0",
			Labels: map[string]string{"node-role.kubernetes.io/worker": ""},
		}},
		{ObjectMeta: metav1.ObjectMeta{
			Name:   "master-0",
			Labels: map[string]string{MasterRoleLabel: ""},
		}},
		{ObjectMeta: metav1.ObjectMeta{Name: "master-1"}},
	}}
	g.Expect(ExpectedMasters(nodes)).To(Equal([]string{"master-0", "master-2"}))
	g.Expect(ExpectedMasters(&corev1.NodeList{})).To(BeEmpty())
}

func TestExpectedSetRevisions(t *testing.T) {
	g := NewWithT(t)

	v4 := ExpectedSessions([]string{"master-0", "master-1"}, []string{"192.168.111.1"})
	v6 := ExpectedSessions([]string{"master-0", "master-1"}, []string{"fd2e:6f44:5dd8:c956::1"})
	revs := ExpectedSetRevisions(append(append([]ExpectedSession{}, v4...), v6...))

	// Idempotent: republishing the same set keeps the identity.
	g.Expect(ExpectedSetRevisions(append(append([]ExpectedSession{}, v4...), v6...))).To(Equal(revs))
	// Order-independent: the same pairs in any order hash identically.
	shuffled := append(append([]ExpectedSession{}, v6...), v4...)
	g.Expect(ExpectedSetRevisions(shuffled)).To(Equal(revs))
	// Both families have distinct, non-empty identities.
	g.Expect(revs["ipv4"]).NotTo(BeEmpty())
	g.Expect(revs["ipv6"]).NotTo(BeEmpty())
	g.Expect(revs["ipv4"]).NotTo(Equal(revs["ipv6"]))

	// A peer-set change changes the family's identity...
	changed := ExpectedSessions([]string{"master-0", "master-1"}, []string{"10.0.0.7"})
	revs2 := ExpectedSetRevisions(append(append([]ExpectedSession{}, changed...), v6...))
	g.Expect(revs2["ipv4"]).NotTo(Equal(revs["ipv4"]))
	// ...but leaves the OTHER family's identity untouched: an IPv4
	// membership change must not reset an IPv6 alert's hold.
	g.Expect(revs2["ipv6"]).To(Equal(revs["ipv6"]))

	// A master-inventory change is also a set change.
	revs3 := ExpectedSetRevisions(append(append([]ExpectedSession{}, v4...), v6...))
	moreMasters := ExpectedSessions([]string{"master-0", "master-1", "master-2"}, []string{"192.168.111.1"})
	revs4 := ExpectedSetRevisions(moreMasters)
	g.Expect(revs4["ipv4"]).NotTo(Equal(revs3["ipv4"]))
}
