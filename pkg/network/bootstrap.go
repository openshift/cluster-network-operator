package network

import (
	"context"

	operv1 "github.com/openshift/api/operator/v1"
	"github.com/openshift/cluster-network-operator/pkg/bootstrap"
	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/platform"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Bootstrap creates resources required by the network plugin on the cloud.
func Bootstrap(ctx context.Context, conf *operv1.Network, client cnoclient.Client, featureGates featuregates.FeatureGate) (*bootstrap.BootstrapResult, error) {
	out := &bootstrap.BootstrapResult{}

	infraStatus, err := platform.InfraStatus(ctx, client)
	if err != nil {
		return nil, err
	}
	out.Infra = *infraStatus

	if conf.Spec.DefaultNetwork.Type == operv1.NetworkTypeOVNKubernetes {
		o, err := bootstrapOVN(ctx, conf, client, infraStatus)
		if err != nil {
			return nil, err
		}
		out.OVN = *o
	}

	out.IPTablesAlerter = iptablesAlerterBootstrap(ctx, client.ClientFor("").CRClient())

	out.TLSProfile, err = GetTLSProfile(ctx, client, infraStatus.HostedControlPlane, featureGates)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func iptablesAlerterBootstrap(ctx context.Context, cl crclient.Reader) bootstrap.IPTablesAlerterBootstrapResult {
	result := bootstrap.IPTablesAlerterBootstrapResult{
		Enabled: true,
	}

	cm := &corev1.ConfigMap{}
	if err := cl.Get(ctx, types.NamespacedName{
		Namespace: "openshift-network-operator",
		Name:      "iptables-alerter-config",
	}, cm); err != nil {
		if !apierrors.IsNotFound(err) {
			klog.Warningf("Error fetching iptables-alerter-config configmap: %v", err)
		}
		return result
	}

	enabled := cm.Data["enabled"]
	if enabled == "false" {
		result.Enabled = false
	} else if enabled != "true" {
		klog.Warningf("Ignoring unexpected iptables-alerter-config value enabled=%q", enabled)
	}

	return result
}
