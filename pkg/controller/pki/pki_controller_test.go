package pki

import (
	"errors"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	configv1alpha1 "github.com/openshift/api/config/v1alpha1"
	netopv1 "github.com/openshift/cluster-network-operator/pkg/apis/network/v1"
	cnofake "github.com/openshift/cluster-network-operator/pkg/client/fake"
	"github.com/openshift/cluster-network-operator/pkg/controller/statusmanager"
	"github.com/openshift/library-go/pkg/pki"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	fakekube "k8s.io/client-go/kubernetes/fake"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	crfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// fakeManager is a manager.Manager stub that lets the reconciler be driven
// with a fake controller-runtime client.
type fakeManager struct {
	manager.Manager
	client crclient.Client
}

func (f *fakeManager) GetClient() crclient.Client { return f.client }

// mutableConfigProvider is a pki.ConfigProvider whose error and spec can be
// changed between reconciles. The reconciler captures the provider pointer
// when it first builds an operatorPKI, so mutability is how a provider
// failure and its recovery are simulated.
type mutableConfigProvider struct {
	err  error
	spec configv1alpha1.PKISpec
}

func (p *mutableConfigProvider) Config() (configv1alpha1.PKISpec, error) {
	if p.err != nil {
		return configv1alpha1.PKISpec{}, p.err
	}
	return pki.NewStaticConfigProvider(p.spec).Config()
}

// validPKISpec returns a fully-specified ECDSA P-256 policy; the resolver
// rejects a spec whose defaults do not name a key algorithm.
func validPKISpec() configv1alpha1.PKISpec {
	return configv1alpha1.PKISpec{
		Certificates: configv1alpha1.PKICertificatePolicy{
			Defaults: configv1alpha1.PKIDefaultCertificateConfig{
				Key: configv1alpha1.PKIKeyConfig{
					Algorithm: configv1alpha1.PKIKeyAlgorithmECDSA,
					ECDSA:     configv1alpha1.PKIECDSAKeyConfig{Curve: configv1alpha1.PKIECDSACurveP256},
				},
			},
		},
	}
}

func testOperatorPKI(namespace, name string) *netopv1.OperatorPKI {
	return &netopv1.OperatorPKI{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      name,
		},
		Spec: netopv1.OperatorPKISpec{
			TargetCert: netopv1.CertSpec{CommonName: "network-operator-test"},
		},
	}
}

func TestPKIProviderErrorAndRecovery(t *testing.T) {
	g := NewGomegaWithT(t)

	ctx := t.Context()
	namespace := "test-ns"
	pkiName := "test-pki"
	pkiKey := types.NamespacedName{Namespace: namespace, Name: pkiName}

	scheme := runtime.NewScheme()
	g.Expect(netopv1.Install(scheme)).To(Succeed())
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())

	providerErr := errors.New("pki config unavailable")
	provider := &mutableConfigProvider{err: providerErr, spec: validPKISpec()}

	kubeClient := fakekube.NewSimpleClientset()
	crClient := crfake.NewClientBuilder().WithScheme(scheme).
		WithObjects(testOperatorPKI(namespace, pkiName)).Build()

	r := &PKIReconciler{
		mgr:       &fakeManager{client: crClient},
		clientset: kubeClient,
		status:    statusmanager.New(cnofake.NewFakeClient(), "network", "standalone"),

		pkis:         map[types.NamespacedName]*operatorPKI{},
		pkiErrs:      map[types.NamespacedName]error{},
		certDuration: 365 * 24 * time.Hour / 2,

		pkiProfileProvider: provider,
	}
	request := reconcile.Request{NamespacedName: pkiKey}

	// With the provider failing, reconciliation must fail, record the
	// error for the status manager, and issue nothing.
	_, err := r.Reconcile(ctx, request)
	g.Expect(err).To(MatchError(providerErr))
	g.Expect(r.pkiErrs).To(HaveKey(pkiKey))
	g.Expect(r.pkiErrs[pkiKey].Error()).To(ContainSubstring("could not reconcile PKI"))
	_, err = kubeClient.CoreV1().Secrets(namespace).Get(ctx, pkiName+"-ca", metav1.GetOptions{})
	g.Expect(err).To(HaveOccurred())
	_, err = kubeClient.CoreV1().Secrets(namespace).Get(ctx, pkiName+"-cert", metav1.GetOptions{})
	g.Expect(err).To(HaveOccurred())

	// Once the provider recovers, the same reconciliation must clear
	// the recorded error and issue the CA and target certificates.
	provider.err = nil
	result, err := r.Reconcile(ctx, request)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(Equal(ResyncPeriod))
	g.Expect(r.pkiErrs).NotTo(HaveKey(pkiKey))

	g.Eventually(func() error {
		_, err := kubeClient.CoreV1().Secrets(namespace).Get(ctx, pkiName+"-ca", metav1.GetOptions{})
		return err
	}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
	g.Eventually(func() error {
		_, err := kubeClient.CoreV1().ConfigMaps(namespace).Get(ctx, pkiName+"-ca", metav1.GetOptions{})
		return err
	}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
	g.Eventually(func() error {
		_, err := kubeClient.CoreV1().Secrets(namespace).Get(ctx, pkiName+"-cert", metav1.GetOptions{})
		return err
	}, 10*time.Second, 100*time.Millisecond).Should(Succeed())
}
