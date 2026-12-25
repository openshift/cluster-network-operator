package fake

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/meta/testrestmapper"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	faketyped "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"

	configv1 "github.com/openshift/api/config/v1"
	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/names"

	osoperclient "github.com/openshift/client-go/operator/clientset/versioned"
	osoperfakeclient "github.com/openshift/client-go/operator/clientset/versioned/fake"
	operatorv1helpers "github.com/openshift/library-go/pkg/operator/v1helpers"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

type FakeClient struct {
	clusterClients map[string]*FakeClusterClient
}

type FakeClusterClient struct {
	// dynclient is an untyped, uncached client for making direct requests
	// against the apiserver.
	dynclient dynamic.Interface

	// addedInformers / addedNoSyncBarrierInformers record informer
	// registrations so tests can assert which lifecycle each informer
	// joined.
	addedInformers              []cache.SharedInformer
	addedNoSyncBarrierInformers []cache.SharedInformer

	// kClient is an fake kubernetes client for kubernetes objects
	kClient kubernetes.Interface

	// crclient is the controller-runtime ClusterClient, for controllers that have
	// not yet been migrated.
	crclient crclient.Client

	osOperClient osoperclient.Interface
}

func (fc *FakeClient) ClientFor(name string) cnoclient.ClusterClient {
	if len(name) == 0 {
		return fc.Default()
	}
	return fc.clusterClients[name]
}

func (fc *FakeClient) Default() cnoclient.ClusterClient {
	return fc.ClientFor(names.DefaultClusterName)
}

func (fc *FakeClient) Start(context.Context) error {
	return nil
}

func (fc *FakeClient) Clients() map[string]cnoclient.ClusterClient {
	out := make(map[string]cnoclient.ClusterClient)
	for k, v := range fc.clusterClients {
		out[k] = v
	}
	return out
}

func isOpenShiftObject(obj crclient.Object) bool {
	kKind, _, _ := scheme.Scheme.ObjectKinds(obj)
	for _, v := range kKind {
		if strings.HasSuffix(v.Group, "openshift.io") {
			return true
		}
	}
	return false
}

// frrK8sListKinds registers the frr-k8s CRD list kinds with the fake
// dynamic client so informers can LIST the resources CNO renders
// (frrnodestates, frrconfigurations).
var frrK8sListKinds = map[schema.GroupVersionResource]string{
	{Group: "frrk8s.metallb.io", Version: "v1beta1", Resource: "frrnodestates"}:     "FRRNodeStateList",
	{Group: "frrk8s.metallb.io", Version: "v1beta1", Resource: "frrconfigurations"}: "FRRConfigurationList",
}

// NewFakeClient creates a fake client with a backing store that contains the given objects.
//
// Note that, due to limitations in the test infrastructure, each client has an independent store.
// This means that changes made in, say, the crclient, won't show up in the Dynamic client or the typed
// Kubernetes client
// TODO: stop using the crclient entirely
// TODO: Somehow convince upstream client-go to allow sharing the store between the dynamic and typed clients.
//
//	(this is't that big a deal since we don't actually use the typed client that much).
func NewFakeClient(objs ...crclient.Object) cnoclient.Client {
	// silly go type conversion
	oo := make([]runtime.Object, 0, len(objs))
	ooTyped := make([]runtime.Object, 0, len(objs))
	for _, o := range objs {
		oo = append(oo, o)
		if !isOpenShiftObject(o) {
			ooTyped = append(ooTyped, o)
		}
	}
	co := &configv1.ClusterOperator{ObjectMeta: metav1.ObjectMeta{Name: ""}}
	proxy := &configv1.Proxy{ObjectMeta: metav1.ObjectMeta{Name: ""}}
	fc := FakeClusterClient{
		kClient:      faketyped.NewClientset(ooTyped...),
		dynclient:    fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, frrK8sListKinds, oo...),
		crclient:     crfake.NewClientBuilder().WithStatusSubresource(co, proxy).WithObjects(objs...).Build(),
		osOperClient: osoperfakeclient.NewClientset(),
	}

	// Create a management cluster client for HyperShift scenarios
	// This represents a separate cluster, so it starts empty
	managementClient := FakeClusterClient{
		kClient:      faketyped.NewClientset(),
		dynclient:    fakedynamic.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, frrK8sListKinds),
		crclient:     crfake.NewClientBuilder().WithStatusSubresource(co).Build(),
		osOperClient: osoperfakeclient.NewClientset(),
	}

	return &FakeClient{
		clusterClients: map[string]*FakeClusterClient{
			names.DefaultClusterName:    &fc,
			names.ManagementClusterName: &managementClient,
		},
	}
}

func (fc *FakeClusterClient) Kubernetes() kubernetes.Interface {
	return fc.kClient
}

func (fc *FakeClusterClient) OpenshiftOperatorClient() osoperclient.Interface {
	return fc.osOperClient
}

func (fc *FakeClusterClient) Config() *rest.Config {
	return nil
}

func (fc *FakeClusterClient) Dynamic() dynamic.Interface {
	return fc.dynclient
}

func (fc *FakeClusterClient) CRClient() crclient.Client {
	return fc.crclient
}

func (fc *FakeClusterClient) RESTMapper() meta.RESTMapper {
	return testrestmapper.TestOnlyStaticRESTMapper(scheme.Scheme)
}

func (fc *FakeClusterClient) Scheme() *runtime.Scheme {
	return scheme.Scheme
}
func (fc *FakeClusterClient) OperatorHelperClient() operatorv1helpers.OperatorClient {
	panic("not implemented!")
}

func (fc *FakeClusterClient) HostPort() (string, string) {
	return "testing", "9999"
}

func (fc *FakeClusterClient) AddCustomInformer(inf cache.SharedInformer) {
	fc.addedInformers = append(fc.addedInformers, inf)
}

// AddCustomInformerWithoutSyncBarrier records out-of-band informer
// registrations so tests can assert which barrier an informer joined.
func (fc *FakeClusterClient) AddCustomInformerWithoutSyncBarrier(inf cache.SharedInformer) {
	fc.addedNoSyncBarrierInformers = append(fc.addedNoSyncBarrierInformers, inf)
}

// AddedInformers returns the informers registered with the startup sync
// barrier.
func (fc *FakeClusterClient) AddedInformers() []cache.SharedInformer {
	return fc.addedInformers
}

// AddedNoSyncBarrierInformers returns the informers registered outside
// the startup sync barrier.
func (fc *FakeClusterClient) AddedNoSyncBarrierInformers() []cache.SharedInformer {
	return fc.addedNoSyncBarrierInformers
}
