package ote

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	admissionapi "k8s.io/pod-security-admission/api"
)

// E2E coverage for the Whereabouts workloads deployed by CNO.
// Verifies that scheduled cleanup releases stale IP allocations.
var _ = Describe("[sig-network] CNO Whereabouts -", func() {
	const (
		networkOperator  = "network.operator.openshift.io/cluster"
		multusNamespace  = "openshift-multus"
		reconciler       = "deployment/whereabouts-ip-reconciler"
		scheduleConfig   = "whereabouts-config"
		stalePool        = "stale-allocation"
		allocationsQuery = "-o=jsonpath={.spec.allocations}"
	)

	var oc *CLI

	BeforeEach(func(ctx context.Context) {
		oc = NewCLIWithPodSecurityLevel("whereabouts", admissionapi.LevelPrivileged)
		oc.SetupNamespace(ctx)
	})

	AfterEach(func(ctx context.Context) {
		oc.TeardownNamespace(ctx)
	})

	It("when an IPPool allocation references a missing Pod, the whereabouts-ip-reconciler Deployment should reclaim it on schedule", Label("Disruptive"), func(ctx context.Context) {
		admin := oc.AsAdmin().WithoutNamespace()

		By("Scheduling the reconciler every minute")
		Expect(admin.Run("create").Args("configmap", scheduleConfig, "-n", multusNamespace,
			"--from-literal=reconciler_cron_expression=* * * * *").Execute(ctx)).To(Succeed(), "failed to create the reconciler schedule")
		DeferCleanup(func(ctx context.Context) {
			Expect(admin.Run("delete").Args("configmap", scheduleConfig, "-n", multusNamespace,
				"--ignore-not-found").Execute(ctx)).To(Succeed(), "failed to delete the reconciler schedule")
		})

		By("Adding a network that uses whereabouts IPAM")
		var original []any
		if out := admin.Run("get").Args(networkOperator,
			"-o=jsonpath={.spec.additionalNetworks}").MustOutput(ctx); out != "" {
			Expect(json.Unmarshal([]byte(out), &original)).To(Succeed(), "failed to parse additionalNetworks")
		}
		DeferCleanup(func(ctx context.Context) {
			patchResourceAsAdmin(ctx, oc, networkOperator, additionalNetworksPatch(original))
		})
		updated := append(append([]any{}, original...), map[string]any{
			"name":      "whereabouts-e2e",
			"namespace": oc.Namespace(),
			"type":      "Raw",
			"rawCNIConfig": `{"cniVersion":"0.3.1","name":"whereabouts-e2e","type":"bridge",` +
				`"ipam":{"type":"whereabouts","range":"192.0.2.0/24"}}`,
		})
		patchResourceAsAdmin(ctx, oc, networkOperator, additionalNetworksPatch(updated))

		By("Waiting for the reconciler to be available")
		Eventually(func(ctx context.Context) (string, error) {
			return admin.Run("get").Args(reconciler, "-n", multusNamespace, "--ignore-not-found",
				"-o=jsonpath={.status.availableReplicas}").Output(ctx)
		}).WithContext(ctx).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Equal("1"),
			"ip-reconciler did not become available")

		By("Creating an allocation for a pod that never existed")
		applyManifest(ctx, oc, fmt.Sprintf(`{
			"apiVersion": "whereabouts.cni.cncf.io/v1alpha1",
			"kind": "IPPool",
			"metadata": {"name": %q, "namespace": %q},
			"spec": {
				"range": "192.0.2.0/24",
				"allocations": {"1": {"id": "stale", "podref": "%s/missing-pod", "ifname": "net1"}}
			}
		}`, stalePool, oc.Namespace(), oc.Namespace()))

		By("Waiting for the allocation to be released")
		Eventually(func(ctx context.Context) (string, error) {
			return oc.AsAdmin().Run("get").Args("ippools.whereabouts.cni.cncf.io", stalePool,
				allocationsQuery).Output(ctx)
		}).WithContext(ctx).WithTimeout(5*time.Minute).WithPolling(5*time.Second).Should(Equal("{}"),
			"ip-reconciler did not release the stale allocation")
	})
})

func additionalNetworksPatch(networks []any) string {
	GinkgoHelper()
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"additionalNetworks": networks}})
	Expect(err).NotTo(HaveOccurred(), "failed to build the additionalNetworks patch")
	return string(patch)
}
