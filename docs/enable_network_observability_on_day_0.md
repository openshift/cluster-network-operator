# Enabling Network Observability on Day 0

CNO can install the [Network Observability Operator](https://docs.openshift.com/container-platform/latest/observability/network_observability/network-observability-overview.html)
(NOO) and create a default `FlowCollector` as part of cluster bring-up, so a cluster
can have network observability running on day 0. This document describes that
behavior, how to control it, and why it's not enabled when an existing cluster
is upgraded.

The logic lives in the observability controller
(`pkg/controller/observability/observability_controller.go`), which watches the
`network.config.openshift.io/cluster` and `network.operator.openshift.io/cluster`
singletons.

## Prerequisites

Two things must be true before CNO attempts installation:

1. **Feature gate.** The `NetworkObservabilityInstall` feature gate must be enabled.
   The `networkObservability` field on `network.config.openshift.io` is itself gated
   behind this same feature gate (see
   `vendor/github.com/openshift/api/config/v1/types_network.go`), so the field only
   exists on releases where the gate is on.
2. **Cluster availability.** CNO waits for `ClusterVersion` to report `Available=true`
   before installing. On day 0, it allows up to 90 minutes for this.

## Configuration

Set the installation policy on the network config CR:

```yaml
apiVersion: config.openshift.io/v1
kind: Network
metadata:
  name: cluster
spec:
  networkObservability:
    installationPolicy: InstallAndEnable   # or NoAction
```

`spec.networkObservability.installationPolicy` accepts:

| Value | Behavior |
| --- | --- |
| `InstallAndEnable` | Install NOO and create the `FlowCollector` **once**. This is the explicit opt-in and overrides the upgrade and SNO (topology) skips. It takes no more action once the condition has reached a terminal state (`Installed`, `PreExisting`, or a terminal failure). After this, CNO is hands off (see below) and does not contine enforcement. |
| `NoAction` | Do not start an install. If an installation is already in progress, this does not stop it. |

If the `networkObservability` section does not exist, it defaults to install unless it's an SNO cluster, in which case it skips the install.

## What CNO installs

When an install proceeds, CNO applies, in order:

1. The OLM resources in `bindata/observability/07-observability-operator.yaml`:
   an `openshift-netobserv-operator` `Namespace`, an `OperatorGroup`, and a `Subscription`
   (`installPlanApproval: Automatic`). The namespace CNO creates is tagged with
   the `network.operator.openshift.io/created-by-cno` annotation. The catalog
   and channel the `Subscription` resolves against are **temporarily defaulted
   to the Network Observability CI build** rather than `redhat-operators` /
   `stable`; see
   [Testing against a Network Observability CI build](#testing-against-a-network-observability-ci-build).
2. Once the operator has installed the `FlowCollector` CRD, the default
   `FlowCollector` named `cluster` is created from `bindata/observability/08-flowcollector.yaml`.
   It sets `spec.namespace: openshift-netobserv`, the namespace NOO deploys the
   Network Observability components (eBPF agent, flowlogs-pipeline, console plugin)
   into. That field is immutable, so changing it means deleting and recreating the
   `FlowCollector`.

Both namespaces carry the `openshift-` prefix so they are recognized as
platform namespaces rather than user workloads.

After a successful install, whether by default or with `InstallAndEnable`, CNO is
**hands off**. The condition latches terminal (`Installed`) and CNO stops managing
Network Observability. This is a one-time action. Deleting the operator or deleting
or changing the `FlowCollector` afterwards will **not** cause CNO to restore them,
and leaving `installationPolicy: InstallAndEnable` set does not trigger a reinstall.
To make CNO act again, see [Resetting the install state](#resetting-the-install-state).

## Day 0 vs. upgrade

A feature behind a gate normally arrives when you upgrade into the release that
graduates it. Since Network Observability consumes cluster resources, silently
enabling it during an upgrade could regress a cluster that was already running fine.
Therefore, Network Observability will not enabled on upgrade. When it detects an
upgrade, it records the re-evaluatable `UpgradedCluster` reason. If you do want
Network Observability, enable it by setting `installationPolicy: InstallAndEnable`.

### How an upgrade is detected

`isClusterUpgraded` reads `ClusterVersion.status.history`, which CVO records
newest-first. The last entry is the initial install and the first is the current
release; if they differ, the cluster was upgraded:

```
upgraded  ⇔  history[len-1].image != history[0].image
```

It compares `image`, not `version`. The release `version` is optional and may be empty
or repeated across distinct releases, whereas `image` is always populated and uniquely
identifies the release, so an upgrade between two builds that share a version string is
still detected. A fresh install has a single history entry (or repeated same-image entries),
so it reads as not upgraded.

## Status condition

CNO reports the outcome on the operator Network CR
(`network.operator.openshift.io/cluster`) status via the
`NetworkObservabilityInstalledByCNO` condition. The `Reason` tells you what happened
and, where relevant, why not. Reasons are grouped by lifecycle.

**Re-evaluatable** (`Status: False`; re-checked every reconcile, can still install):

| Reason | Message |
| --- | --- |
| `FeatureGateDisabled` | NetworkObservabilityInstall feature gate is not enabled |
| `NoAction` | Installation policy is set to NoAction so it will not install Network Observability. |
| `SNO` | Single control-plane cluster. Network Observability will not be installed, even if control-plane nodes are added later. Set installationPolicy to InstallAndEnable to install it. |
| `UpgradedCluster` | Cluster was upgraded; Network Observability is not enabled on upgrade. Set installationPolicy to InstallAndEnable to install it. |
| `InvalidCatalogConfig` | Network Observability catalog configuration is invalid: `<reason>` (see [Testing against a Network Observability CI build](#testing-against-a-network-observability-ci-build)) |

**In-progress** (`Status: False`; the install is underway):

| Reason | Message |
| --- | --- |
| `WaitingForCluster` | Waiting for the cluster to be available |
| `InstallingOperator` | Installing Network Observability Operator... |
| `CreatingFlowCollector` | Creating FlowCollector instance... |

**Transient** (`Status: False`; a step failed and is being retried; these keep the
20-minute install clock running, and the apply-failure messages carry the underlying
cause):

| Reason | Message |
| --- | --- |
| `OperatorApplyFailed` | Failed to install Network Observability Operator: `<err>`. Will retry in `<interval>`. |
| `FlowCollectorApplyFailed` | Failed to create FlowCollector: `<err>`. Will retry in `<interval>`. |
| `RollbackFailed` | Failed to roll back OLM resources. Retrying. |

**Terminal** (CNO stops acting; `Installed` is `Status: True`, the rest are `Status: False`):

| Reason | Message |
| --- | --- |
| `Installed` | Network Observability has been installed. Will not be managed by CNO. |
| `PreExisting` | FlowCollector CRD already exists. Will not be managed by CNO. |
| `ClusterNotAvailable` | Cluster did not become available within 90 minutes. Will not retry. |
| `OperatorInstallFailed` | Failed to install Network Observability Operator within 20 minutes. Rolled back. Will not retry. |
| `FlowCollectorCreateFailed` | Failed to create FlowCollector within 20 minutes. Rolled back the operator, but the FlowCollector CRD remains. Will not retry. |

## Timeouts and rollback

- CNO waits up to **90 minutes** for the cluster to become available
  (`clusterAvailableTimeout`). If it never does, the condition latches
  `ClusterNotAvailable`.
- If the cluster is available, CNO has **20 minutes** to finish the install
  (`installTimeout`), measured from the later of the install attempt and cluster
  availability so an already-up cluster does not consume the budget.
- If the install does not complete in time, CNO **rolls back** the OLM resources it
  created (`Subscription`, then `OperatorGroup`, then the operator CSV, and the
  namespace only if CNO created it; the `FlowCollector` CRD is intentionally left in
  place) and latches a terminal failure named for the phase that did not finish
  (`OperatorInstallFailed` or `FlowCollectorCreateFailed`). Rollback matters because
  OLM is a standing controller that would otherwise keep driving the install after CNO
  has given up. If rollback itself fails, CNO reports `RollbackFailed` and retries.
  It does not roll back the FlowCollector CRD if it was created.

## Resetting the install state

Because CNO installs once and then hands off, there is no supported in-band way to ask
it to "do it again." The only way back to the original, pre-install state is a manual
**factory reset**: undo the install and clear CNO's latched decision so the controller
re-evaluates from scratch on its next reconcile, exactly as if this were day 0.

> **Warning:** This edits the operator CR's status subresource directly, which is not a
> routine operation. Treat it as a deliberate, destructive reset, not a config toggle.
> Do it only when you intend to tear down and re-drive the whole decision.

> **Only when CNO owns the install.** Step 1 deletes NOO and the `FlowCollector` CRD,
> which cascade-deletes every `FlowCollector` CR. Run the full procedure only for a
> CNO-owned install (reason `Installed`) or the `FlowCollectorCreateFailed` reason, whose
> rollback leaves the CRD in place. Do **not** run it against a `PreExisting` install.
> There, CNO did not create those resources, so another controller owns them and deleting
> them would break that owner's installation. Removing them is only safe after
> coordinating with the current owner. If you merely want CNO to re-evaluate a
> `PreExisting` cluster, clearing the condition (step 2) alone is enough, though with the
> CRD still present CNO will just record `PreExisting` again.

1. **Uninstall what CNO installed.** Delete the `FlowCollector` CR, uninstall NOO
   (its `Subscription`, `OperatorGroup`, and CSV in the `openshift-netobserv-operator`
   namespace), and delete the `FlowCollector` CRD. Optionally delete the
   `openshift-netobserv-operator` namespace. This step matters. If the `FlowCollector` CRD is
   left in place, clearing the condition in step 2 makes CNO record `PreExisting`
   rather than reinstall. To be completely clean, delete the service accounts, roles,
   and role bindings that NOO creates. See the documentation on how to "Uninstall the
   Network Observability Operator".

2. **Clear CNO's latched decision.** Remove the `NetworkObservabilityInstalledByCNO`
   condition from the operator Network status:

   ```console
   $ oc edit network.operator.openshift.io/cluster --subresource=status
   # delete the NetworkObservabilityInstalledByCNO entry under status.conditions
   ```

**Recovering from a terminal failure.** Since CNO only attempts to enable Network
Observability once, the only way to have it retry on a failure is to reset the
status condition. Before you do this, make sure you remove the FlowCollector CRD
first if it exists.

## Testing against a Network Observability CI build

> [!WARNING]
> **The defaults are currently flipped to the CI build, and must be reverted
> before release.** Out of the box CNO now creates a `netobserv-dev-catalog`
> `CatalogSource` serving
> `quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main`
> and subscribes to its `latest` channel, rather than installing the released
> operator from `redhat-operators`. That is an unsigned community build from a
> rolling tag, rebuilt on every merge to netobserv `main`.
>
> To restore the shipped behavior, revert the `TEMPORARY -- DO NOT SHIP` block
> in `pkg/controller/observability/observability_controller.go`, which sets
> `defaultCatalogImage`, `defaultCatalogSource` and `defaultChannel`. There is
> no runtime way to turn it off: with a catalog image defaulted, an unset and an
> empty `NETOBSERV_CATALOG_IMAGE` cannot be told apart.

Three environment variables on the CNO process control which catalog the
`Subscription` resolves against.

| Env var | Default (temporary) | Default (on revert) | Effect |
| --- | --- | --- | --- |
| `NETOBSERV_CATALOG_SOURCE` | `netobserv-dev-catalog` | `redhat-operators` | `Subscription` `spec.source` |
| `NETOBSERV_SUBSCRIPTION_CHANNEL` | `latest` | `stable` | `Subscription` `spec.channel` |
| `NETOBSERV_CATALOG_IMAGE` | `...-catalog:v0.0.0-sha-main` | *(empty)* | When non-empty, CNO also **creates** a `CatalogSource` named by `NETOBSERV_CATALOG_SOURCE` in `openshift-marketplace` serving this image, from `bindata/observability/06-catalog-source.yaml` |

They are deliberately **not** declared on the CNO deployment in `manifests/`:
they are a test knob, not supported configuration.

A catalog image combined with a `NETOBSERV_CATALOG_SOURCE` naming one of the
catalogs the cluster ships (`redhat-operators`, `certified-operators`,
`community-operators`, `redhat-marketplace`) is rejected with the
`InvalidCatalogConfig` condition: CNO would otherwise overwrite that catalog and
break every other operator on the cluster.

### What NetObserv CI publishes

[`netobserv/network-observability-operator`](https://github.com/netobserv/network-observability-operator)
pushes a catalog image on every merge and, for PRs labelled `ok-to-test`, per PR:

| Build | Catalog image |
| --- | --- |
| Latest `main` | `quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main` |
| A release branch | `...-catalog:v0.0.0-sha-release-1.11` |
| A pull request | `...-catalog:v0.0.0-sha-<8-char-head-sha>` (expires after two weeks) |

These bundles carry the channels **`latest`** and `community` — not `stable` —
so `NETOBSERV_SUBSCRIPTION_CHANNEL` must be set as well. The OLM package name is
`netobserv-operator` upstream and downstream alike, so `spec.name` is unchanged.

So, to install the latest CI build from `main`:

```bash
NETOBSERV_CATALOG_IMAGE=quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main
NETOBSERV_CATALOG_SOURCE=netobserv-dev-catalog
NETOBSERV_SUBSCRIPTION_CHANNEL=latest
```

### Setting them

Either way, CVO must stop reconciling the CNO deployment first, which
`hack/overrides-patch.yaml` does.

1. **Running CNO locally** (simplest). `hack/run-locally.sh` already applies that
   patch, scales the in-cluster operator to zero, and execs the binary with
   `env $(cat "${CLUSTER_DIR}/env.sh")`. Append the three variables to
   `${CLUSTER_DIR}/env.sh`; nothing on the cluster changes.

2. **In-cluster CNO.**

   ```console
   $ oc patch --type=json -p "$(cat hack/overrides-patch.yaml)" clusterversion version
   $ oc set env deployment/network-operator -n openshift-network-operator \
       NETOBSERV_CATALOG_IMAGE=quay.io/netobserv/network-observability-operator-catalog:v0.0.0-sha-main \
       NETOBSERV_CATALOG_SOURCE=netobserv-dev-catalog \
       NETOBSERV_SUBSCRIPTION_CHANNEL=latest
   ```

### Caveats

- **Set them before the install happens.** CNO installs once and latches
  `Installed`; changing the variables afterwards does nothing. To re-drive the
  install, do the [factory reset](#resetting-the-install-state) first.
- **The rolling `v0.0.0-sha-main` tag does not auto-upgrade.** Its CSV is always
  named `netobserv-operator.v0.0.0-sha-main`, so even with `registryPoll: 1m` and
  `installPlanApproval: Automatic`, OLM sees no version change when the image is
  rebuilt. Delete the CSV to pick up a newer build, or pin a per-PR sha tag.
- Rollback on install timeout deletes the `CatalogSource` only when CNO created
  it, i.e. only when `NETOBSERV_CATALOG_IMAGE` is set.

## Notes and edge cases

- **Pre-existing install.** If the `FlowCollector` CRD already exists and CNO did not
  create it, CNO reports `PreExisting` and does not manage Network Observability.
- **SNO ordering.** On a single-node cluster that was also upgraded, the upgrade check
  runs first, so the reason is `UpgradedCluster` (the more actionable one) rather than
  `SNO`. Both can be overridden by `InstallAndEnable`.
- **Hand-off, not liveness.** `NetworkObservabilityInstalledByCNO` records that CNO
  performed (or declined) the install; it is not re-validated against live state after
  it latches terminal. Removing the operator out-of-band later does not change it.
