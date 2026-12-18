package operconfig

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/openshift/cluster-network-operator/pkg/network"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// inventorySnapshot collects the inventory as the sorted set of
// "node|peer|family|revision" keys the current snapshot exposes.
func inventorySnapshot(t *testing.T) []string {
	t.Helper()
	ch := make(chan prometheus.Metric, 128)
	go func() {
		bgpVIPExpected.Collect(ch)
		close(ch)
	}()
	var out []string
	for m := range ch {
		var d dto.Metric
		if err := m.Write(&d); err != nil {
			t.Fatalf("failed to read collected metric: %v", err)
		}
		parts := map[string]string{}
		for _, lp := range d.Label {
			parts[lp.GetName()] = lp.GetValue()
		}
		if d.GetGauge().GetValue() != 1.0 {
			t.Fatalf("expected series value 1, got %v", d.GetGauge().GetValue())
		}
		out = append(out, strings.Join(
			[]string{parts["node"], parts["peer"], parts["family"], parts["revision"]}, "|"))
	}
	sort.Strings(out)
	return out
}

func snapshotKeys(t *testing.T, sessions []network.ExpectedSession) []string {
	t.Helper()
	revisions := network.ExpectedSetRevisions(sessions)
	out := make([]string, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, fmt.Sprintf("%s|%s|%s|%s", s.Node, s.Peer, s.Family, revisions[s.Family]))
	}
	sort.Strings(out)
	return out
}

func equalSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPublishBGPVIPGauges(t *testing.T) {
	g := NewWithT(t)
	masters := []string{"master-0", "master-1"}
	peers := []string{"192.168.111.1", "fd2e:6f44:5dd8:c956::1"}

	publishBGPVIPGauges(masters, peers)

	// The complete expected set is published, each series carrying its
	// set's stable identity.
	want := snapshotKeys(t, network.ExpectedSessions(masters, peers))
	g.Expect(inventorySnapshot(t)).To(Equal(want))

	// A peer-set change replaces the inventory wholesale - atomically:
	// the old peers' series are gone and every remaining series carries
	// the NEW set's identity.
	publishBGPVIPGauges(masters, []string{"10.0.0.7"})
	want2 := snapshotKeys(t, network.ExpectedSessions(masters, []string{"10.0.0.7"}))
	g.Expect(inventorySnapshot(t)).To(Equal(want2))
	g.Expect(want2[0]).To(ContainSubstring(network.ExpectedSetRevisions(
		network.ExpectedSessions(masters, []string{"10.0.0.7"}))["ipv4"]))
}

func TestResetBGPVIPGauges(t *testing.T) {
	// Publish something first, then verify the reset path withdraws
	// everything: a failed inventory read must leave NO series behind
	// that an alert could mistake for an expectation.
	publishBGPVIPGauges([]string{"master-0"}, []string{"192.168.111.1"})
	resetBGPVIPGauges()
	if got := inventorySnapshot(t); len(got) != 0 {
		t.Fatalf("expected empty inventory after reset, got %v", got)
	}

	// Republish and confirm the reset did not break subsequent updates.
	publishBGPVIPGauges([]string{"master-0"}, []string{"192.168.111.1"})
	want := snapshotKeys(t, network.ExpectedSessions([]string{"master-0"}, []string{"192.168.111.1"}))
	if got := inventorySnapshot(t); !equalSets(got, want) {
		t.Fatalf("expected republished inventory %v, got %v", want, got)
	}
}

// TestPublishBGPVIPGaugesAtomicSnapshot is the scrape-race regression:
// a scrape during an inventory replacement must see either the complete
// old set or the complete new one - never a mixed or partial set, and
// never new peers paired with an old identity (which would let the
// alert's hold carry over). The collector publishes one immutable
// snapshot per scrape, so concurrent publishes and collects can only
// interleave at whole-snapshot granularity.
func TestPublishBGPVIPGaugesAtomicSnapshot(t *testing.T) {
	g := NewWithT(t)
	masters := []string{"master-0", "master-1", "master-2"}
	oldPeers := []string{"192.168.111.1"}
	newPeers := []string{"192.168.111.1", "10.0.0.7"}
	setA := snapshotKeys(t, network.ExpectedSessions(masters, oldPeers))
	setB := snapshotKeys(t, network.ExpectedSessions(masters, newPeers))
	// The two sets must differ in identity as well as membership.
	g.Expect(setA).NotTo(Equal(setB))

	publishBGPVIPGauges(masters, oldPeers)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				got := inventorySnapshot(t)
				if !equalSets(got, setA) && !equalSets(got, setB) {
					t.Errorf("scrape observed a mixed or partial snapshot:\n got  %v\n want %v or %v", got, setA, setB)
					return
				}
			}
		}
	}()
	for i := 0; i < 500; i++ {
		if i%2 == 0 {
			publishBGPVIPGauges(masters, newPeers)
		} else {
			publishBGPVIPGauges(masters, oldPeers)
		}
	}
	close(stop)
	wg.Wait()
}
