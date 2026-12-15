package network

import (
	"testing"

	. "github.com/onsi/gomega"
	operv1 "github.com/openshift/api/operator/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

var NoIPAMConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{Type: operv1.NetworkTypeRaw, Name: "net-attach-1", RawCNIConfig: "{}"},
			{Type: operv1.NetworkTypeRaw, Name: "net-attach-2", RawCNIConfig: "{}"},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var DHCPConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type:         operv1.NetworkTypeRaw,
				Name:         "net-attach-dhcp",
				RawCNIConfig: "{\"cniVersion\":\"0.3.0\",\"type\":\"macvlan\",\"master\":\"eth0\",\"mode\":\"bridge\",\"ipam\":{\"type\":\"dhcp\"}}",
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var WhereaboutsConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type:         operv1.NetworkTypeRaw,
				Name:         "net-attach-whereabouts",
				RawCNIConfig: "{\"cniVersion\":\"0.3.0\",\"type\":\"macvlan\",\"master\":\"eth0\",\"mode\":\"bridge\",\"ipam\":{\"type\":\"whereabouts\",\"range\": \"192.168.2.225/28\"}}",
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var WhereaboutsConflistConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type:         operv1.NetworkTypeRaw,
				Name:         "net-attach-whereabouts",
				RawCNIConfig: "{\"cniVersion\":\"0.4.0\",\"name\":\"test-whereabouts-chain\",\"plugins\":[{\"type\":\"bridge\",\"name\":\"mybridge\",\"bridge\":\"whereaboutsbr0\",\"ipam\":{\"type\":\"whereabouts\",\"range\":\"192.0.2.0/24\"}}]}",
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var InvalidIPAMConfig = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type:         operv1.NetworkTypeRaw,
				Name:         "net-attach-dhcp",
				RawCNIConfig: "{\"cniVersion\":\"0.3.0\",\"type\":\"macvlan\",\"master\":\"eth0\",\"mode\":\"bridge\",\"ipam\":\"invalid\"}",
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var DHCPConfigSimpleMacvlan = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type: operv1.NetworkTypeSimpleMacvlan,
				Name: "net-attach-1",
				SimpleMacvlanConfig: &operv1.SimpleMacvlanConfig{
					IPAMConfig: &operv1.IPAMConfig{
						Type: operv1.IPAMTypeDHCP,
					},
					Master: "eth0",
					Mode:   operv1.MacvlanModeBridge,
				},
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

var NoDHCPConfigSimpleMacvlan = operv1.Network{
	Spec: operv1.NetworkSpec{
		AdditionalNetworks: []operv1.AdditionalNetworkDefinition{
			{
				Type: operv1.NetworkTypeSimpleMacvlan,
				Name: "net-attach-1",
				SimpleMacvlanConfig: &operv1.SimpleMacvlanConfig{
					IPAMConfig: &operv1.IPAMConfig{
						Type: operv1.IPAMTypeStatic,
						StaticIPAMConfig: &operv1.StaticIPAMConfig{
							Addresses: []operv1.StaticIPAMAddresses{
								{
									Address: "10.1.1.2/24",
									Gateway: "10.1.1.1",
								},
							},
							Routes: []operv1.StaticIPAMRoutes{
								{
									Destination: "0.0.0.0/0",
									Gateway:     "10.1.1.1",
								},
							},
							DNS: &operv1.StaticIPAMDNS{
								Nameservers: []string{"10.1.1.1"},
								Domain:      "macvlantest.example",
								Search: []string{
									"testdomain1.example",
									"testdomain2.example",
								},
							},
						},
					},
					Master: "eth0",
					Mode:   operv1.MacvlanModeBridge,
				},
			},
		},
		ServiceNetwork: []string{"172.30.0.0/16"},
		ClusterNetwork: []operv1.ClusterNetworkEntry{
			{
				CIDR:       "10.128.0.0/15",
				HostPrefix: 23,
			},
		},
		DefaultNetwork: operv1.DefaultNetworkDefinition{
			Type: operv1.NetworkTypeOVNKubernetes,
		},
	},
}

// TestRenderWithDHCP tests a rendering with the DHCP daemonset.
func TestRenderWithDHCP(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := DHCPConfig.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "dhcp-daemon")))
}

// TestRenderWithWhereabouts tests a rendering with the whereabouts-reconciler.
func TestRenderWithWhereabouts(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := WhereaboutsConfig.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "whereabouts-reconciler")))
}

// TestRenderWithWhereabouts tests a rendering with the whereabouts-reconciler.
func TestRenderWithWhereaboutsConflist(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := WhereaboutsConflistConfig.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "whereabouts-reconciler")))
}

// TestRenderWhereaboutsIPReconciler tests that the cluster-wide ip-reconciler is
// rendered, next to the per-node DaemonSet, only when whereabouts IPAM is used.
func TestRenderWhereaboutsIPReconciler(t *testing.T) { //nolint:tparallel // t.Setenv is not allowed in parallel tests
	deploymentID := HaveKubernetesID("Deployment", "openshift-multus", "whereabouts-ip-reconciler")
	daemonSetID := HaveKubernetesID("DaemonSet", "openshift-multus", "whereabouts-reconciler")
	networkPolicyID := HaveKubernetesID("NetworkPolicy", "openshift-multus", "whereabouts-ip-reconciler")

	t.Setenv("WHEREABOUTS_CNI_IMAGE", "whereabouts-image")

	for name, tc := range map[string]struct {
		network  operv1.Network
		rendered bool
	}{
		"whereabouts config":   {network: WhereaboutsConfig, rendered: true},
		"whereabouts conflist": {network: WhereaboutsConflistConfig, rendered: true},
		"no IPAM":              {network: NoIPAMConfig},
		"invalid IPAM":         {network: InvalidIPAMConfig},
		"DHCP IPAM":            {network: DHCPConfig},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewGomegaWithT(t)

			config := &tc.network.DeepCopy().Spec
			fillDefaults(config, nil)

			objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
			g.Expect(err).NotTo(HaveOccurred())

			if !tc.rendered {
				g.Expect(objs).NotTo(ContainElement(deploymentID))
				g.Expect(objs).NotTo(ContainElement(daemonSetID))
				g.Expect(objs).NotTo(ContainElement(networkPolicyID))
				return
			}
			g.Expect(objs).To(ContainElement(daemonSetID))
			g.Expect(objs).To(ContainElement(deploymentID))
			g.Expect(objs).To(ContainElement(networkPolicyID))

			deployment := &appsv1.Deployment{}
			networkPolicy := &networkingv1.NetworkPolicy{}
			for _, obj := range objs {
				if obj.GetName() != "whereabouts-ip-reconciler" {
					continue
				}
				switch obj.GetKind() {
				case "Deployment":
					g.Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, deployment)).To(Succeed())
				case "NetworkPolicy":
					g.Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, networkPolicy)).To(Succeed())
				}
			}

			// ip-reconciler has no leader election, so two replicas must never overlap.
			g.Expect(deployment.Spec.Replicas).To(HaveValue(BeEquivalentTo(1)))
			g.Expect(deployment.Spec.Strategy.Type).To(Equal(appsv1.RecreateDeploymentStrategyType))

			podSpec := deployment.Spec.Template.Spec
			g.Expect(podSpec.HostNetwork).To(BeFalse())
			// Without this policy, default-deny blocks API access from the pod network.
			g.Expect(networkPolicy.Spec).To(Equal(networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: deployment.Spec.Template.Labels},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
				Egress:      []networkingv1.NetworkPolicyEgressRule{{}},
			}))
			g.Expect(podSpec.ServiceAccountName).To(Equal("multus-ancillary-tools"))
			// Tolerating NoExecute would keep the only replica bound to a dead node.
			g.Expect(podSpec.Tolerations).To(ConsistOf(corev1.Toleration{
				Key:      "node-role.kubernetes.io/master",
				Operator: corev1.TolerationOpExists,
				Effect:   corev1.TaintEffectNoSchedule,
			}))

			g.Expect(podSpec.Containers).To(HaveLen(1))
			container := podSpec.Containers[0]
			g.Expect(container.Image).To(Equal("whereabouts-image"))
			g.Expect(container.Command).To(Equal([]string{"/usr/src/whereabouts/bin/ip-reconciler"}))
			// On the pod network, the API server is reached through its Service.
			g.Expect(container.Env).To(BeEmpty())
			g.Expect(container.SecurityContext).To(HaveValue(Equal(corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				ReadOnlyRootFilesystem:   new(true),
				RunAsNonRoot:             new(true),
				RunAsUser:                new(int64(65534)),
				SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			})))
			g.Expect(container.VolumeMounts).To(ConsistOf(
				corev1.VolumeMount{Name: "cron-scheduler-configmap", MountPath: "/cron-schedule"},
				corev1.VolumeMount{Name: "whereabouts-flatfile-configmap", MountPath: "/etc/cni/net.d/whereabouts.d"},
			))

			configMaps := map[string]*corev1.ConfigMapVolumeSource{}
			for _, volume := range podSpec.Volumes {
				configMaps[volume.Name] = volume.ConfigMap
			}
			schedule := configMaps["cron-scheduler-configmap"]
			g.Expect(schedule).NotTo(BeNil())
			g.Expect(schedule.Name).To(Equal("whereabouts-config"))
			g.Expect(schedule.Optional).To(HaveValue(BeTrue()))
			g.Expect(schedule.Items).To(ConsistOf(corev1.KeyToPath{Key: "reconciler_cron_expression", Path: "config"}))
			defaults := configMaps["whereabouts-flatfile-configmap"]
			g.Expect(defaults).NotTo(BeNil())
			g.Expect(defaults.Name).To(Equal("whereabouts-flatfile-config"))
		})
	}
}

// TestRenderNoIPAM tests a rendering WITHOUT an IPAM configured.
func TestRenderNoIPAM(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := NoIPAMConfig.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "dhcp-daemon")))
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("CronJob", "openshift-multus", "ip-reconciler")))
}

// TestRenderInvalidIPAMConfig tests a rendering without auxiliary IPAM, due to an invalid IPAM configuration.
func TestRenderInvalidIPAMConfig(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := InvalidIPAMConfig.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "dhcp-daemon")))
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("CronJob", "openshift-multus", "ip-reconciler")))
}

// TestRenderWithDHCPSimpleMacvlan tests a rendering with the DHCP daemonset SimpleMacvlan.
func TestRenderWithDHCPSimpleMacvlan(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := DHCPConfigSimpleMacvlan.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).To(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "dhcp-daemon")))
}

// TestRenderNoDHCPSimpleMacvlan tests a rendering WITHOUT the DHCP daemonset SimpleMacvlan.
func TestRenderNoDHCPSimpleMacvlan(t *testing.T) {
	g := NewGomegaWithT(t)

	crd := NoDHCPConfigSimpleMacvlan.DeepCopy()
	config := &crd.Spec
	fillDefaults(config, nil)

	objs, err := renderMultus(config, fakeBootstrapResult(), manifestDir)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(objs).NotTo(ContainElement(HaveKubernetesID("DaemonSet", "openshift-multus", "dhcp-daemon")))
}
