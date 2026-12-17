package network

import (
	"testing"
	"time"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var bridgeNow = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func proofTime(offset time.Duration) metav1.Time {
	return metav1.NewTime(bridgeNow.Add(offset))
}

func stateWithProof(valid bool, probe metav1.Time, uid string, gen int64) *FRRNodeStateStatusLite {
	return &FRRNodeStateStatusLite{
		AppliedRevisions: []AppliedRevision{{
			Namespace:  "openshift-frr-k8s",
			Name:       "bgp-vip",
			UID:        uid,
			Generation: gen,
		}},
		CurrentProofValid: valid,
		ProbeTime:         probe,
	}
}

func TestEvaluateBGPVIPProof(t *testing.T) {
	current := FRRConfigurationIdentity{UID: "uid-AAA", Generation: 3}
	masters := []string{"master-1", "master-0"}

	t.Run("ready when fresh valid proof matches identity", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-time.Minute), "uid-AAA", 3),
			"master-1": stateWithProof(true, proofTime(-MaxProbeAge+time.Minute), "uid-AAA", 3),
		}
		out := EvaluateBGPVIPProof(current, masters, states, bridgeNow)
		g.Expect(out).To(HaveLen(2))
		for _, st := range out {
			g.Expect(st.Ready).To(BeTrue())
			g.Expect(st.Reason).To(Equal("ok"))
			g.Expect(st.CurrentUID).To(Equal("uid-AAA"))
		}
		// Deterministically ordered.
		g.Expect(out[0].Node).To(Equal("master-0"))
		g.Expect(out[1].Node).To(Equal("master-1"))
	})

	t.Run("expected node missing cannot count as ready", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-time.Minute), "uid-AAA", 3),
		}
		out := EvaluateBGPVIPProof(current, masters, states, bridgeNow)
		g.Expect(out[1].Node).To(Equal("master-1"))
		g.Expect(out[1].Ready).To(BeFalse())
		g.Expect(out[1].Reason).To(Equal("missing"))
	})

	t.Run("invalid proof cannot count as ready", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(false, proofTime(-time.Minute), "uid-AAA", 3),
		}
		out := EvaluateBGPVIPProof(current, []string{"master-0"}, states, bridgeNow)
		g.Expect(out[0].Ready).To(BeFalse())
		g.Expect(out[0].Reason).To(Equal("invalid-proof"))
	})

	t.Run("silent producer becomes stale", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-MaxProbeAge-time.Second), "uid-AAA", 3),
		}
		out := EvaluateBGPVIPProof(current, []string{"master-0"}, states, bridgeNow)
		g.Expect(out[0].Ready).To(BeFalse())
		g.Expect(out[0].Reason).To(Equal("stale"))
	})

	t.Run("future-dated evidence cannot count as ready", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(time.Minute), "uid-AAA", 3),
		}
		out := EvaluateBGPVIPProof(current, []string{"master-0"}, states, bridgeNow)
		g.Expect(out[0].Ready).To(BeFalse())
		g.Expect(out[0].Reason).To(Equal("future-dated"))
	})

	t.Run("identity mismatch on generation", func(t *testing.T) {
		g := NewWithT(t)
		states := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-time.Minute), "uid-AAA", 4),
		}
		out := EvaluateBGPVIPProof(current, []string{"master-0"}, states, bridgeNow)
		g.Expect(out[0].Ready).To(BeFalse())
		g.Expect(out[0].Reason).To(Equal("identity-mismatch"))
	})

	t.Run("recovery returns to ready", func(t *testing.T) {
		g := NewWithT(t)
		// Before: stale. After: the producer resumes and reapplies.
		stale := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-MaxProbeAge-time.Hour), "uid-AAA", 3),
		}
		g.Expect(EvaluateBGPVIPProof(current, []string{"master-0"}, stale, bridgeNow)[0].Ready).To(BeFalse())
		fresh := map[string]*FRRNodeStateStatusLite{
			"master-0": stateWithProof(true, proofTime(-30*time.Second), "uid-AAA", 3),
		}
		g.Expect(EvaluateBGPVIPProof(current, []string{"master-0"}, fresh, bridgeNow)[0].Ready).To(BeTrue())
	})
}

func TestEvaluateBGPVIPProofUIDRecreation(t *testing.T) {
	g := NewWithT(t)
	current := FRRConfigurationIdentity{UID: "uid-NEW", Generation: 3}
	// The node still advertises proof for the deleted object: same
	// generation, old UID - and its stamp matches the old input, so
	// currentProofValid is even true. Only the UID match catches it.
	states := map[string]*FRRNodeStateStatusLite{
		"master-0": stateWithProof(true, proofTime(-time.Minute), "uid-OLD", 3),
	}
	out := EvaluateBGPVIPProof(current, []string{"master-0"}, states, bridgeNow)
	g.Expect(out[0].Ready).To(BeFalse())
	g.Expect(out[0].Reason).To(Equal("identity-mismatch"))
}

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

func TestParseFRRNodeStateStatus(t *testing.T) {
	g := NewWithT(t)
	// The dynamic client JSON-decodes the status, so numerics arrive as
	// float64 - generation must survive that (regression: an int64-only
	// type assertion silently zeroed it and permanently failed the
	// identity match).
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "frrk8s.metallb.io/v1beta1",
		"kind":       "FRRNodeState",
		"metadata":   map[string]any{"name": "master-0"},
		"status": map[string]any{
			"appliedRevisions": []any{map[string]any{
				"namespace":  "openshift-frr-k8s",
				"name":       "bgp-vip",
				"uid":        "uid-AAA",
				"generation": float64(3),
			}},
			"currentProofValid": true,
			"probeTime":         "2026-12-16T11:59:00Z",
		},
	}}
	st, err := ParseFRRNodeStateStatus(obj)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.CurrentProofValid).To(BeTrue())
	g.Expect(st.AppliedRevisions).To(Equal([]AppliedRevision{{
		Namespace: "openshift-frr-k8s", Name: "bgp-vip", UID: "uid-AAA", Generation: 3,
	}}))
	g.Expect(st.ProbeTime.UTC().Format(time.RFC3339)).To(Equal("2026-12-16T11:59:00Z"))

	// Boot state: no status at all decodes to zero values.
	boot := &unstructured.Unstructured{Object: map[string]any{
		"kind":     "FRRNodeState",
		"metadata": map[string]any{"name": "master-0"},
	}}
	st, err = ParseFRRNodeStateStatus(boot)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.AppliedRevisions).To(BeEmpty())
	g.Expect(st.CurrentProofValid).To(BeFalse())
	g.Expect(st.ProbeTime.IsZero()).To(BeTrue())

	// Wrong kind is an error.
	_, err = ParseFRRNodeStateStatus(&unstructured.Unstructured{Object: map[string]any{
		"kind": "FRRConfiguration",
	}})
	g.Expect(err).To(HaveOccurred())
}

func TestParseFRRConfigurationSnapshot(t *testing.T) {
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
	snap, err := ParseFRRConfigurationSnapshot(obj)
	g.Expect(err).NotTo(HaveOccurred())
	// Identity and peers come from ONE object: the exact rendered CR the
	// nodes are proving against.
	g.Expect(snap.Identity).To(Equal(FRRConfigurationIdentity{UID: "uid-AAA", Generation: 3}))
	g.Expect(snap.Peers).To(Equal([]string{"192.168.111.1", "fd2e:6f44:5dd8:c956::1"}))

	// No neighbors is a valid EMPTY expectation, not a read failure.
	empty, err := ParseFRRConfigurationSnapshot(&unstructured.Unstructured{Object: map[string]any{
		"kind":     "FRRConfiguration",
		"metadata": map[string]any{"name": "bgp-vip", "uid": "uid-B", "generation": int64(1)},
		"spec": map[string]any{
			"bgp": map[string]any{"routers": []any{}},
		},
	}})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(empty.Peers).To(BeEmpty())

	// Malformed inventory fails closed: wrong kind, nil object, or a
	// neighbor without an address must be an error, never a partial
	// expectation.
	_, err = ParseFRRConfigurationSnapshot(&unstructured.Unstructured{Object: map[string]any{
		"kind": "FRRNodeState",
	}})
	g.Expect(err).To(HaveOccurred())

	_, err = ParseFRRConfigurationSnapshot(nil)
	g.Expect(err).To(HaveOccurred())

	_, err = ParseFRRConfigurationSnapshot(&unstructured.Unstructured{Object: map[string]any{
		"kind":     "FRRConfiguration",
		"metadata": map[string]any{"name": "bgp-vip", "uid": "uid-C", "generation": int64(2)},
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
	// nodes; membership must be keyed on presence, never on value
	// (regression: a value comparison skipped every master).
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
