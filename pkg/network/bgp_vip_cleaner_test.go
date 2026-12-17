package network

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
	operv1 "github.com/openshift/api/operator/v1"
	appsv1 "k8s.io/api/apps/v1"
	uns "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
)

// statusCleanerSelectorArg renders the frr-k8s bundle and returns the
// statuscleaner Deployment's --frrk8s-selector argument.
func statusCleanerSelectorArg(t *testing.T, bgpVIP bool) string {
	t.Helper()
	conf := &operv1.NetworkSpec{
		AdditionalRoutingCapabilities: &operv1.AdditionalRoutingCapabilities{
			Providers: []operv1.RoutingCapabilitiesProvider{operv1.RoutingCapabilitiesProviderFRR},
		},
	}
	objs, err := renderAdditionalRoutingCapabilities(conf, fakeBootstrapResult(), manifestDir, bgpVIP)
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	cleaner := mustFindRenderedObj[*appsv1.Deployment](t, objs, "Deployment", "frr-k8s-statuscleaner")
	for _, arg := range cleaner.Spec.Template.Spec.Containers[0].Args {
		if strings.HasPrefix(arg, "--frrk8s-selector=") {
			return strings.TrimPrefix(arg, "--frrk8s-selector=")
		}
	}
	t.Fatal("the cleaner deployment has no --frrk8s-selector argument")
	return ""
}

// TestStatusCleanerSelectorBGPVIP pins the lab-discovered cleaner
// regression: in BGP VIP mode the real FRR pods take two forms - the
// DaemonSet pods on workers (app=frr-k8s, component=frr-k8s) and the
// control-plane static-pod mirrors (app=frr-k8s only, no component
// label). The cleaner's pod selector decides which pods preserve an
// FRRNodeState, so it must match BOTH forms while excluding the
// metrics-only companion (component=frr-k8s-master-monitor): a node
// with only a companion has no real FRR pod and must still be cleaned.
// The cleaner's own pod - which also hosts the webhook - carries no
// app label, so it can never preserve a node either.
func TestStatusCleanerSelectorBGPVIP(t *testing.T) {
	g := NewWithT(t)

	sel, err := labels.Parse(statusCleanerSelectorArg(t, true))
	g.Expect(err).NotTo(HaveOccurred())

	// DaemonSet form (workers): preserved.
	g.Expect(sel.Matches(labels.Set{"app": "frr-k8s", "component": "frr-k8s"})).To(BeTrue(),
		"the cleaner must preserve state for the DaemonSet pod form")
	// Static-pod mirror form (masters): preserved - this is the
	// regression: the old component=frr-k8s selection missed it and
	// deleted the masters' FRRNodeState while their pods ran.
	g.Expect(sel.Matches(labels.Set{"app": "frr-k8s"})).To(BeTrue(),
		"the cleaner must preserve state for the static-pod mirror form")
	// Metrics-only companion: excluded - a node with only a companion
	// must still be cleaned.
	g.Expect(sel.Matches(labels.Set{"app": "frr-k8s", "component": "frr-k8s-master-monitor"})).To(BeFalse(),
		"the metrics-only companion must not preserve a node's state")
	// The cleaner/webhook pod itself: excluded.
	g.Expect(sel.Matches(labels.Set{"component": "frr-k8s-statuscleaner"})).To(BeFalse(),
		"the cleaner's own pod must not preserve a node's state")
}

// TestStatusCleanerSelectorNonBGP pins the non-BGP selection: unchanged.
func TestStatusCleanerSelectorNonBGP(t *testing.T) {
	g := NewWithT(t)
	g.Expect(statusCleanerSelectorArg(t, false)).To(Equal("component=frr-k8s"))
}

// TestStatusCleanerScrapeSelectorsUnchanged pins the scrape path: the
// cleaner fix must not touch the master-monitor ServiceMonitor's
// selectors or the node relabeling the session-loss rule depends on.
func TestStatusCleanerScrapeSelectorsUnchanged(t *testing.T) {
	g := NewWithT(t)

	conf := &operv1.NetworkSpec{
		AdditionalRoutingCapabilities: &operv1.AdditionalRoutingCapabilities{
			Providers: []operv1.RoutingCapabilitiesProvider{operv1.RoutingCapabilitiesProviderFRR},
		},
	}
	objs, err := renderAdditionalRoutingCapabilities(conf, fakeBootstrapResult(), manifestDir, true)
	g.Expect(err).NotTo(HaveOccurred())

	index := -1
	for i, obj := range objs {
		if obj.GetKind() == "ServiceMonitor" && obj.GetName() == "frr-k8s-master-monitor" {
			index = i
			break
		}
	}
	g.Expect(index).NotTo(Equal(-1), "the master-monitor ServiceMonitor must render")
	sm := objs[index]

	matchLabels, found, err := uns.NestedStringMap(sm.Object, "spec", "selector", "matchLabels")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	g.Expect(matchLabels).To(Equal(map[string]string{"name": "frr-k8s-master-monitor"}))

	relabelings, found, err := uns.NestedSlice(sm.Object, "spec", "endpoints")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(found).To(BeTrue())
	var hasNodeRelabel bool
	for _, ep := range relabelings {
		endpoint, ok := ep.(map[string]any)
		if !ok {
			continue
		}
		actions, _, _ := uns.NestedSlice(endpoint, "relabelings")
		for _, a := range actions {
			action, ok := a.(map[string]any)
			if !ok {
				continue
			}
			if target, _, _ := uns.NestedString(action, "targetLabel"); target == "node" {
				if source, _, _ := uns.NestedStringSlice(action, "sourceLabels"); len(source) == 1 && source[0] == "__meta_kubernetes_pod_node_name" {
					hasNodeRelabel = true
				}
			}
		}
	}
	g.Expect(hasNodeRelabel).To(BeTrue(), "the node relabeling the session-loss rule depends on must be unchanged")
}
