package client

import (
	"context"
	"testing"
	"time"

	"k8s.io/client-go/tools/cache"
)

// neverSyncingInformer stands in for a dynamic informer whose resource
// does not exist yet (e.g. a CRD the operator itself renders later):
// its cache never reports synced and Run parks forever.
type neverSyncingInformer struct {
	started chan struct{}
}

func newNeverSyncingInformer() *neverSyncingInformer {
	return &neverSyncingInformer{started: make(chan struct{})}
}

func (i *neverSyncingInformer) AddEventHandler(cache.ResourceEventHandler) (cache.ResourceEventHandlerRegistration, error) {
	return nil, nil
}
func (i *neverSyncingInformer) AddEventHandlerWithResyncPeriod(cache.ResourceEventHandler, time.Duration) (cache.ResourceEventHandlerRegistration, error) {
	return nil, nil
}
func (i *neverSyncingInformer) AddEventHandlerWithOptions(cache.ResourceEventHandler, cache.HandlerOptions) (cache.ResourceEventHandlerRegistration, error) {
	return nil, nil
}
func (i *neverSyncingInformer) RemoveEventHandler(cache.ResourceEventHandlerRegistration) error {
	return nil
}
func (i *neverSyncingInformer) GetStore() cache.Store {
	return cache.NewStore(cache.MetaNamespaceKeyFunc)
}
func (i *neverSyncingInformer) GetController() cache.Controller { return nil }
func (i *neverSyncingInformer) Run(stopCh <-chan struct{}) {
	close(i.started)
	<-stopCh
}
func (i *neverSyncingInformer) RunWithContext(_ context.Context) {}
func (i *neverSyncingInformer) HasSynced() bool                  { return false }
func (i *neverSyncingInformer) HasSyncedChecker() cache.DoneChecker {
	return neverDoneChecker{}
}

// neverDoneChecker is a DoneChecker that never completes, matching the
// informer's never-syncing store.
type neverDoneChecker struct{}

func (neverDoneChecker) Name() string                           { return "never-syncing" }
func (neverDoneChecker) Done() <-chan struct{}                  { return nil }
func (i *neverSyncingInformer) LastSyncResourceVersion() string { return "" }
func (i *neverSyncingInformer) SetWatchErrorHandler(cache.WatchErrorHandler) error {
	return nil
}
func (i *neverSyncingInformer) SetWatchErrorHandlerWithContext(cache.WatchErrorHandlerWithContext) error {
	return nil
}
func (i *neverSyncingInformer) SetTransform(cache.TransformFunc) error { return nil }
func (i *neverSyncingInformer) IsStopped() bool                        { return false }
func (i *neverSyncingInformer) AddIndexers(cache.Indexers) error       { return nil }
func (i *neverSyncingInformer) GetIndexer() cache.Indexer {
	return cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
}

// immediatelySyncingInformer stands in for an informer whose resource
// exists at startup: its cache reports synced right away.
type immediatelySyncingInformer struct{ neverSyncingInformer }

func newImmediatelySyncingInformer() *immediatelySyncingInformer {
	return &immediatelySyncingInformer{neverSyncingInformer{started: make(chan struct{})}}
}

func (i *immediatelySyncingInformer) HasSynced() bool { return true }

// TestNoSyncBarrierInformersAreRunButNotAwaited pins the deadlock
// regression: an informer registered through
// AddCustomInformerWithoutSyncBarrier (watching a CRD the operator
// itself renders) must be run under the client lifecycle, yet must NOT
// participate in the startup sync barrier - otherwise Start blocks
// forever on a resource that only the operator's own reconciliation can
// create.
func TestNoSyncBarrierInformersAreRunButNotAwaited(t *testing.T) {
	c := &OperatorClusterClient{}

	never := newNeverSyncingInformer()
	c.AddCustomInformerWithoutSyncBarrier(never)

	synced := newImmediatelySyncingInformer()
	c.AddCustomInformer(synced)

	// The barrier wait must complete even though `never` never syncs.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.waitForCustomInformers(ctx); err != nil {
		t.Fatalf("startup barrier waited on the no-sync-barrier informer: %v", err)
	}

	// Registration keeps the two sets separate.
	if len(c.informers) != 1 || c.informers[0] != cache.SharedInformer(synced) {
		t.Fatalf("barrier informer set changed: %v", c.informers)
	}
	if len(c.informersNoSyncBarrier) != 1 || c.informersNoSyncBarrier[0] != cache.SharedInformer(never) {
		t.Fatalf("no-barrier informer set wrong: %v", c.informersNoSyncBarrier)
	}

	// startCustomInformers runs BOTH sets under the lifecycle without
	// blocking on either.
	done := make(chan struct{})
	go func() {
		c.startCustomInformers(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startCustomInformers blocked")
	}
	select {
	case <-never.started:
	case <-time.After(2 * time.Second):
		t.Fatal("no-barrier informer was not run")
	}
}

// TestBarrierInformersAreAwaited proves the test above can detect the
// deadlock shape: a never-syncing informer registered through the
// barrier API must hold the startup barrier until the context expires.
func TestBarrierInformersAreAwaited(t *testing.T) {
	c := &OperatorClusterClient{}
	c.AddCustomInformer(newNeverSyncingInformer())

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := c.waitForCustomInformers(ctx); err == nil {
		t.Fatal("expected the startup barrier to wait for the barrier informer")
	}
}

// TestAddCustomInformerWithoutSyncBarrierAfterStart mirrors
// AddCustomInformer's late-registration behavior: informers registered
// after Start run immediately under the client's context.
func TestAddCustomInformerWithoutSyncBarrierAfterStart(t *testing.T) {
	c := &OperatorClusterClient{started: true, donech: make(chan struct{})}
	inf := newNeverSyncingInformer()
	c.AddCustomInformerWithoutSyncBarrier(inf)
	select {
	case <-inf.started:
	case <-time.After(2 * time.Second):
		t.Fatal("late-registered no-barrier informer was not run")
	}
}
