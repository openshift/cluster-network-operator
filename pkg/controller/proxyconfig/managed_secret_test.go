package proxyconfig

import (
	"context"
	"strings"
	"sync"
	"testing"

	configv1 "github.com/openshift/api/config/v1"
	cnofake "github.com/openshift/cluster-network-operator/pkg/client/fake"
	"github.com/openshift/cluster-network-operator/pkg/controller/statusmanager"
	"github.com/openshift/cluster-network-operator/pkg/names"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes/scheme"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestPublishManagedProxyCredentialsSecret(t *testing.T) {
	inlineHTTP := "http://inline:inlinepass@proxy.example.com:3128"
	secretUser, secretPass := "secretuser", "secretpass"
	secret := credentialsSecret("proxy-creds", map[string][]byte{
		"username": []byte(secretUser),
		"password": []byte(secretPass),
	})
	proxy := proxyWithSpec(configv1.ProxySpec{
		HTTPProxy:         inlineHTTP,
		HTTPSProxy:        inlineHTTP,
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})

	var mu sync.Mutex
	var writes []string
	track := func(op string, obj crclient.Object) {
		mu.Lock()
		defer mu.Unlock()
		gvk := obj.GetObjectKind().GroupVersionKind()
		if gvk.Kind == "" {
			switch obj.(type) {
			case *corev1.Secret:
				writes = append(writes, op+":Secret/"+obj.GetNamespace()+"/"+obj.GetName())
			case *configv1.Proxy:
				writes = append(writes, op+":Proxy/"+obj.GetName())
			default:
				writes = append(writes, op+":"+obj.GetName())
			}
			return
		}
		writes = append(writes, op+":"+gvk.Kind+"/"+obj.GetNamespace()+"/"+obj.GetName())
	}

	objs := []crclient.Object{
		proxy,
		secret,
		networkWithClusterCIDR("10.128.0.0/14"),
		infrastructureWithAPIServer("api-int.example.com"),
		clusterConfigMap(),
	}
	client := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithStatusSubresource(&configv1.Proxy{}, &configv1.ClusterOperator{}).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.CreateOption) error {
				track("create", obj)
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.UpdateOption) error {
				track("update", obj)
				return c.Update(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c crclient.Client, subResourceName string, obj crclient.Object, opts ...crclient.SubResourceUpdateOption) error {
				track("status", obj)
				return c.Status().Update(ctx, obj, opts...)
			},
		}).
		Build()

	reconciler := &ReconcileProxyConfig{
		client: client,
		status: statusmanager.New(cnofake.NewFakeClient(objs...), "network", names.StandAloneClusterName),
	}
	reconcileProxyConfig(t, reconciler)

	gotSecret := &corev1.Secret{}
	if err := client.Get(context.Background(), names.ProxyCredentialsSecret(), gotSecret); err != nil {
		t.Fatalf("managed secret missing: %v", err)
	}
	for _, key := range []string{
		names.ProxyCredentialsManagedHTTPProxyKey,
		names.ProxyCredentialsManagedHTTPSProxyKey,
		names.ProxyCredentialsManagedNoProxyKey,
	} {
		if _, ok := gotSecret.Data[key]; !ok {
			t.Fatalf("managed secret missing key %q", key)
		}
	}
	if gotSecret.Annotations[names.OpenShiftComponent] != names.ClusterNetworkOperatorJiraComponent {
		t.Fatalf("missing owning-component annotation")
	}
	httpProxy := string(gotSecret.Data[names.ProxyCredentialsManagedHTTPProxyKey])
	if !strings.Contains(httpProxy, secretUser) || strings.Contains(httpProxy, "inlinepass") {
		t.Fatalf("managed httpProxy = %q, want Secret credentials", redactProxyURL(httpProxy))
	}

	status := getProxyStatus(t, client)
	if status.HTTPProxy != inlineHTTP {
		t.Fatalf("status.HTTPProxy = %q, want inline spec URL %q", status.HTTPProxy, inlineHTTP)
	}
	if status.CredentialsSecret.Name != names.ProxyCredentialsSecretName {
		t.Fatalf("status.CredentialsSecret.Name = %q, want %q", status.CredentialsSecret.Name, names.ProxyCredentialsSecretName)
	}
	if status.NoProxy == "" {
		t.Fatal("expected computed noProxy in status")
	}
	if string(gotSecret.Data[names.ProxyCredentialsManagedNoProxyKey]) != status.NoProxy {
		t.Fatalf("managed noProxy %q != status noProxy %q", gotSecret.Data[names.ProxyCredentialsManagedNoProxyKey], status.NoProxy)
	}

	mu.Lock()
	defer mu.Unlock()
	secretIdx, statusIdx := -1, -1
	for i, w := range writes {
		if strings.Contains(w, "Secret/"+names.ProxyCredentialsSecretNamespace+"/"+names.ProxyCredentialsSecretName) && secretIdx < 0 {
			secretIdx = i
		}
		if strings.HasPrefix(w, "status:Proxy") || strings.Contains(w, "status:Proxy/") {
			statusIdx = i
		}
	}
	if secretIdx < 0 || statusIdx < 0 {
		t.Fatalf("expected Secret and status writes, got %v", writes)
	}
	if secretIdx > statusIdx {
		t.Fatalf("expected Secret write before status write, got %v", writes)
	}
}

func TestRotateSourceSecretUpdatesManagedSecret(t *testing.T) {
	secret := credentialsSecret("proxy-creds", map[string][]byte{
		"username": []byte("user1"),
		"password": []byte("pass1"),
	})
	proxy := proxyWithSpec(configv1.ProxySpec{
		HTTPProxy:         "http://inline:inlinepass@proxy.example.com:3128",
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})
	client, reconciler := newProxyConfigReconciler(t, proxy, secret, networkWithClusterCIDR("10.128.0.0/14"), infrastructureWithAPIServer("api-int.example.com"))
	reconcileProxyConfig(t, reconciler)

	before := getProxyStatus(t, client)
	secret.Data["password"] = []byte("pass2")
	if err := client.Update(context.Background(), secret); err != nil {
		t.Fatalf("update source secret: %v", err)
	}
	reconcileProxyConfig(t, reconciler)

	gotSecret := &corev1.Secret{}
	if err := client.Get(context.Background(), names.ProxyCredentialsSecret(), gotSecret); err != nil {
		t.Fatalf("get managed secret: %v", err)
	}
	httpProxy := string(gotSecret.Data[names.ProxyCredentialsManagedHTTPProxyKey])
	if !strings.Contains(httpProxy, "pass2") {
		t.Fatalf("managed secret not rotated: %q", redactProxyURL(httpProxy))
	}
	after := getProxyStatus(t, client)
	if after.HTTPProxy != before.HTTPProxy || after.CredentialsSecret != before.CredentialsSecret {
		t.Fatalf("status changed on rotation: before=%+v after=%+v", before, after)
	}
}

func TestNoProxyChangeUpdatesManagedSecret(t *testing.T) {
	secret := credentialsSecret("proxy-creds", map[string][]byte{
		"username": []byte("user"),
		"password": []byte("pass"),
	})
	proxy := proxyWithSpec(configv1.ProxySpec{
		HTTPProxy:         "http://proxy.example.com:3128",
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})
	network := networkWithClusterCIDR("10.128.0.0/14")
	client, reconciler := newProxyConfigReconciler(t, proxy, secret, network, infrastructureWithAPIServer("api-int.example.com"))
	reconcileProxyConfig(t, reconciler)

	before := &corev1.Secret{}
	if err := client.Get(context.Background(), names.ProxyCredentialsSecret(), before); err != nil {
		t.Fatalf("get managed secret: %v", err)
	}
	beforeNoProxy := string(before.Data[names.ProxyCredentialsManagedNoProxyKey])

	network.Status.ClusterNetwork = []configv1.ClusterNetworkEntry{{CIDR: "10.128.0.0/13"}}
	if err := client.Update(context.Background(), network); err != nil {
		t.Fatalf("update network: %v", err)
	}
	reconcileRequest(t, reconciler, reconcile.Request{NamespacedName: names.Proxy()})

	after := &corev1.Secret{}
	if err := client.Get(context.Background(), names.ProxyCredentialsSecret(), after); err != nil {
		t.Fatalf("get managed secret: %v", err)
	}
	afterNoProxy := string(after.Data[names.ProxyCredentialsManagedNoProxyKey])
	if afterNoProxy == beforeNoProxy {
		t.Fatalf("expected managed noProxy to change, still %q", afterNoProxy)
	}
	if !strings.Contains(afterNoProxy, "10.128.0.0/13") {
		t.Fatalf("expected expanded CIDR in managed noProxy, got %q", afterNoProxy)
	}
	status := getProxyStatus(t, client)
	if status.NoProxy != afterNoProxy {
		t.Fatalf("status noProxy %q != managed %q", status.NoProxy, afterNoProxy)
	}
}

func TestManagedSecretIdempotentReconcile(t *testing.T) {
	secret := credentialsSecret("proxy-creds", map[string][]byte{
		"username": []byte("user"),
		"password": []byte("pass"),
	})
	proxy := proxyWithSpec(configv1.ProxySpec{
		HTTPProxy:         "http://proxy.example.com:3128",
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})
	objs := []crclient.Object{
		proxy, secret,
		networkWithClusterCIDR("10.128.0.0/14"),
		infrastructureWithAPIServer("api-int.example.com"),
		clusterConfigMap(),
	}

	var mu sync.Mutex
	var writes int
	client := fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithStatusSubresource(&configv1.Proxy{}, &configv1.ClusterOperator{}).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.CreateOption) error {
				if _, ok := obj.(*corev1.Secret); ok && obj.GetName() == names.ProxyCredentialsSecretName {
					mu.Lock()
					writes++
					mu.Unlock()
				}
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c crclient.WithWatch, obj crclient.Object, opts ...crclient.UpdateOption) error {
				if _, ok := obj.(*corev1.Secret); ok && obj.GetName() == names.ProxyCredentialsSecretName {
					mu.Lock()
					writes++
					mu.Unlock()
				}
				return c.Update(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c crclient.Client, subResourceName string, obj crclient.Object, opts ...crclient.SubResourceUpdateOption) error {
				mu.Lock()
				writes++
				mu.Unlock()
				return c.Status().Update(ctx, obj, opts...)
			},
		}).Build()

	reconciler := &ReconcileProxyConfig{
		client: client,
		status: statusmanager.New(cnofake.NewFakeClient(objs...), "network", names.StandAloneClusterName),
	}
	reconcileProxyConfig(t, reconciler)
	mu.Lock()
	first := writes
	writes = 0
	mu.Unlock()
	if first == 0 {
		t.Fatal("expected writes on first reconcile")
	}

	reconcileProxyConfig(t, reconciler)
	mu.Lock()
	second := writes
	mu.Unlock()
	if second != 0 {
		t.Fatalf("expected no writes on second reconcile, got %d", second)
	}
}

func TestCredentialsValidationFailureWritesNothing(t *testing.T) {
	proxy := proxyWithSpec(configv1.ProxySpec{
		HTTPProxy:         "http://proxy.example.com:3128",
		CredentialsSecret: configv1.SecretNameReference{Name: "proxy-creds"},
	})
	// No source Secret → validation fails.
	client, reconciler := newProxyConfigReconciler(t, proxy, networkWithClusterCIDR("10.128.0.0/14"), infrastructureWithAPIServer("api-int.example.com"))
	_, err := reconciler.Reconcile(context.Background(), reconcile.Request{NamespacedName: names.Proxy()})
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unexpected error: %v", err)
	}

	got := &corev1.Secret{}
	err = client.Get(context.Background(), names.ProxyCredentialsSecret(), got)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected managed secret absent, got err=%v secret=%v", err, got)
	}
	status := getProxyStatus(t, client)
	if status.CredentialsSecret.Name != "" || status.HTTPProxy != "" {
		t.Fatalf("expected no status publish on failure, got %+v", status)
	}
}
