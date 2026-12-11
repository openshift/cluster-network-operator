package operator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	configv1 "github.com/openshift/api/config/v1"
	features "github.com/openshift/api/features"
	configclient "github.com/openshift/client-go/config/clientset/versioned"
	configinformers "github.com/openshift/client-go/config/informers/externalversions"
	"github.com/openshift/library-go/pkg/controller/controllercmd"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"
	"github.com/openshift/library-go/pkg/operator/events"
	"github.com/openshift/library-go/pkg/operator/loglevel"
	"github.com/openshift/library-go/pkg/operator/management"
	"github.com/openshift/library-go/pkg/operator/managementstatecontroller"
	pkipkg "github.com/openshift/library-go/pkg/pki"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"k8s.io/utils/clock"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/controller"
	"github.com/openshift/cluster-network-operator/pkg/controller/connectivitycheck"
	pkictrl "github.com/openshift/cluster-network-operator/pkg/controller/pki"
	"github.com/openshift/cluster-network-operator/pkg/controller/statusmanager"
	tlscontroller "github.com/openshift/cluster-network-operator/pkg/controller/tls"
	"github.com/openshift/cluster-network-operator/pkg/hypershift"
	"github.com/openshift/cluster-network-operator/pkg/names"

	ctlog "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

// Operator is the higher-level manager that builds a client and starts the controllers.
// It also starts the controller-tools manager, which then manages all controllers
// that use the controller-tools scaffolding.
type Operator struct {
	client  cnoclient.Client
	manager manager.Manager

	StatusManager *statusmanager.StatusManager
}

var logger = klog.NewKlogr()

// StartFeatureGateAccessor starts watching the cluster feature gates and waits up to
// one minute for the initial observation.
func StartFeatureGateAccessor(ctx context.Context, client cnoclient.Client) (featuregates.FeatureGateAccess, error) {
	klog.Infof("Fetching cluster feature gates...")
	kubeConfig := client.Default().Config()
	configClient, err := configclient.NewForConfig(kubeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create config client for feature gates: %w", err)
	}
	configInformers := configinformers.NewSharedInformerFactory(configClient, 10*time.Minute)
	desiredVersion := os.Getenv("RELEASE_VERSION")
	missingVersion := "0.0.1-snapshot"

	kubeClient := client.Default().Kubernetes()
	controllerRef, err := events.GetControllerReferenceForCurrentPod(ctx, kubeClient, names.AppliedNamespace, nil)
	if err != nil {
		klog.Warningf("unable to get owner reference, falling back to namespace: %v", err)
	}

	eventRecorder := events.NewKubeRecorderWithOptions(
		kubeClient.CoreV1().Events(names.AppliedNamespace),
		events.RecommendedClusterSingletonCorrelatorOptions(),
		"network-operator",
		controllerRef,
		clock.RealClock{},
	)

	featureGateAccessor := featuregates.NewFeatureGateAccess(
		desiredVersion,
		missingVersion,
		configInformers.Config().V1().ClusterVersions(),
		configInformers.Config().V1().FeatureGates(),
		eventRecorder,
	)

	go featureGateAccessor.Run(ctx)
	go configInformers.Start(wait.NeverStop)
	klog.Infof("Waiting for feature gates initialization...")
	select {
	case <-featureGateAccessor.InitialFeatureGatesObserved():
		featureGates, err := featureGateAccessor.CurrentFeatureGates()
		if err != nil {
			return nil, fmt.Errorf("failed to get current feature gates: %w", err)
		}
		klog.Infof("FeatureGates initialized: knownFeatureGates=%v", featureGates.KnownFeatures())
	case <-time.After(1 * time.Minute):
		return nil, fmt.Errorf("timed out waiting for FeatureGate detection")
	}

	return featureGateAccessor, nil
}

func RunOperator(ctx context.Context, controllerConfig *controllercmd.ControllerContext, inClusterClientName string,
	extraClusters map[string]string, featureGateAccessor featuregates.FeatureGateAccess, triggerRestart context.CancelFunc) error {
	o := &Operator{}

	var err error

	// Call SetLogger before adding controller-runtime client to prevent controller-runtime
	// complaining about it after 30 seconds of binaries lifetime
	// https://github.com/kubernetes-sigs/controller-runtime/blob/main/pkg/log/log.go#L54
	ctlog.SetLogger(logger)
	if o.client, err = cnoclient.NewClient(controllerConfig.KubeConfig, controllerConfig.ProtoKubeConfig, inClusterClientName, extraClusters); err != nil {
		return err
	}

	// initialize the controller-runtime environment
	o.manager, err = manager.New(o.client.Default().Config(), manager.Options{
		MapperProvider: func(_ *rest.Config, _ *http.Client) (meta.RESTMapper, error) {
			return o.client.Default().RESTMapper(), nil
		},
		Metrics: metricsserver.Options{BindAddress: "0"},
		Logger:  klog.Background(),
	})
	if err != nil {
		return err
	}

	// In HyperShift use the infrastructure name to differentiate between resources deployed by the management cluster CNO and CNO deployed in the hosted clusters control plane namespace
	// Without that the CNO running against the management cluster would pick the resources rendered by the hosted cluster CNO
	cluster := names.StandAloneClusterName
	if hcp := hypershift.NewHyperShiftConfig(); hcp.Enabled {
		// retry every 5s up to 60s
		var backoff = wait.Backoff{
			Steps:    12,
			Duration: 5 * time.Second,
			Factor:   1.0,
			Jitter:   0.1,
		}
		infraConfig := &configv1.Infrastructure{}

		err := retry.OnError(backoff, func(error) bool { return true }, func() error {
			if err := o.client.Default().CRClient().Get(ctx, types.NamespacedName{Name: "cluster"}, infraConfig); err != nil {
				return fmt.Errorf("failed to get infrastructure 'cluster': %w", err)
			}
			if infraConfig.Status.InfrastructureName == "" {
				return fmt.Errorf("infrastructureName not set in infrastructure 'cluster'")
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("failed to get infrastructure name: %w", err)
		}
		cluster = infraConfig.Status.InfrastructureName
	}

	klog.Infof("Creating status manager for %s cluster", cluster)
	o.StatusManager = statusmanager.New(o.client, "network", cluster)
	defer utilruntime.HandleCrash(o.StatusManager.SetDegradedOnPanicAndCrash)

	featureGates, err := featureGateAccessor.CurrentFeatureGates()
	if err != nil {
		return err
	}

	// Set up PKI profile provider if ConfigurablePKI is enabled.
	// Register the PKI informer on a configInformers factory and wait for cache sync.
	var pkiProfileProvider pkipkg.PKIProfileProvider
	if featureGates.Enabled(features.FeatureGateConfigurablePKI) {
		configClient, err := configclient.NewForConfig(o.client.Default().Config())
		if err != nil {
			return fmt.Errorf("failed to create config client for PKI informer: %w", err)
		}
		configInformers := configinformers.NewSharedInformerFactory(configClient, 10*time.Minute)
		configInformers.Config().V1alpha1().PKIs().Informer()
		configInformers.Start(wait.NeverStop)
		syncCtx, cancel := context.WithTimeout(ctx, 1*time.Minute)
		defer cancel()
		for t, synced := range configInformers.WaitForCacheSync(syncCtx.Done()) {
			if !synced {
				return fmt.Errorf("timed out waiting for config informer sync for %v", t)
			}
		}
		pkiProfileProvider = pkipkg.NewClusterPKIProfileProvider(
			configInformers.Config().V1alpha1().PKIs().Lister(),
		)
	}

	// Set PKI profile provider before adding controllers
	pkictrl.SetPKIProfileProvider(pkiProfileProvider)

	// Add controller-runtime controllers
	klog.Info("Adding controller-runtime controllers")
	if err := controller.AddToManager(o.manager, o.StatusManager, o.client, featureGates); err != nil {
		return fmt.Errorf("failed to add controllers to manager: %w", err)
	}

	// Add TLS restart controller
	klog.Info("Adding TLS restart controller")
	if err := tlscontroller.Add(o.manager, o.client, triggerRestart); err != nil {
		return fmt.Errorf("failed to add TLS restart controller: %w", err)
	}

	// Initialize individual (non-controller-runtime) controllers

	// logLevelController reacts to changes in the operator spec loglevel
	logLevelController := loglevel.NewClusterOperatorLoggingController(o.client.Default().OperatorHelperClient(), controllerConfig.EventRecorder)

	// managementStateController syncs Operator.Spec.ManagementState down to
	// an Operator.Status.Condition
	managementStateController := managementstatecontroller.NewOperatorManagementStateController("cluster-network-operator", o.client.Default().OperatorHelperClient(), controllerConfig.EventRecorder)
	management.SetOperatorNotRemovable()

	// TODO: Enable the library-go ClusterOperatorStatusController once
	// https://github.com/openshift/library-go/issues/936 is resolved.

	// Start informers
	if err := o.client.Start(ctx); err != nil {
		return fmt.Errorf("failed to start client: %w", err)
	}

	// Start controllers
	klog.Info("Starting controller-manager")
	go func() {
		err := o.manager.Start(ctx)
		if err != nil {
			klog.Fatalf("Failed to start controller-runtime manager: %v", err)
		}
	}()
	go logLevelController.Run(ctx, 1)
	go managementStateController.Run(ctx, 1)
	if err := connectivitycheck.Start(ctx, o.client.Default().Config()); err != nil {
		klog.Errorf("Failed to start connectivitycheck controller: %v", err)
	}

	<-ctx.Done()

	return nil
}
