# BGP VIP alert runbooks (draft)

Draft operator runbooks for the BGP VIP session-loss warning (OPNET-838).
These are staged here for review; when the CNO pull request opens, the
content moves to `openshift/runbooks` at
`alerts/cluster-network-operator/BGPVIPSessionLoss.md` and
`alerts/cluster-network-operator/BGPVIPMetricsCollectorFailed.md`, matching
the `runbook_url` annotations rendered by
[`bindata/network/frr-k8s/alert-rules.yaml`](../bindata/network/frr-k8s/alert-rules.yaml).

## How the warning is computed

The alert joins two data sources, both scraped by the platform Prometheus:

- **The expectation**, published by CNO on its authenticated metrics
  endpoint (the `openshift_network_operator_ipsec_state` precedent):
  - `openshift_network_operator_bgp_vip_expected_sessions{node,peer,family}`
    — every session an independently expected control-plane node must
    establish in steady state, the family derived from the peer
    address. Both the peers and the identity they are proved against
    come from the **same current `bgp-vip` FRRConfiguration snapshot**:
    until CNO publishes a new CR, an edited `BGPVIPConfig` changes
    neither, so expectations and proof can never come from different
    revisions of the configuration. `hostOverrides` reach only the boot
    peers file and are replaced at the CR handoff, so they do not
    participate. A failed inventory read withdraws every series (fail
    closed).
  - `openshift_network_operator_bgp_vip_proof_ready{node}` — 1 only when
    the node's `FRRNodeState` publishes applied proof that is valid,
    identity-matching (current `bgp-vip` FRRConfiguration UID **and**
    generation) and fresh; 0 otherwise. Absent, invalid, expired and
    future-dated evidence are never ready. Reasons are visible in
    `openshift_network_operator_bgp_vip_proof_info{node,reason,...}`.
  - `openshift_network_operator_bgp_vip_probe_timestamp{node}` — the raw
    probe time. The rule compares it against query time (300s bound), so
    **proof expiry works even when no watch event arrives**: a silent
    producer stops counting without anything republishing the gauges.
- **The observation**, from the existing `frr-k8s-master-monitor`
  ServiceMonitor: `frrk8s_bgp_session_up{node,peer,vrf="default"}`, 1
  when Established. The series carry a `node` label relabeled from the
  pod's node metadata.

`BGPVIPSessionLoss` fires per address family, after 30 minutes sustained,
only when ALL of the following hold:

1. the family has a nonempty expected-session inventory;
2. every expected session is *observed down by a healthy scrape target,
   all from the same target*: the pair's latest **instant** session
   sample (so a Prometheus stale marker for a removed target takes
   effect immediately — no range selector can revive its last sample)
   must be 0 with its own timestamp inside the **2-minute observation
   bound**, and that same target — joined on `instance` — must be
   scraped successfully (`up == 1`) with a healthy BGP collector
   (`frrk8s_scrape_success{collector="bgp"} == 1`). During a companion
   restart a healthy replacement on the same node therefore cannot
   validate the old, failed target's down sample. A fresh Established
   sample from any target blocks the pair, so duplicate targets never
   mask one another's current observation;
3. every expected master publishes fresh, valid, identity-matching
   applied proof — the applied-config prerequisite, so sessions down
   because the config never applied do not masquerade as a ToR failure.

Unrelated peers, worker targets and other vrfs never join the
`(node, peer)` match; a family that stays up keeps the alert silent even
when the other family is fully down (dual-stack isolation).

## BGPVIPSessionLoss

**Meaning:** every expected BGP VIP session of one address family
(`family` label: `ipv4` or `ipv6`) has been observed down for the
sustained window on every independently expected control-plane node,
*and* every such node proved the current `bgp-vip` FRRConfiguration is
applied with fresh evidence.

**What it does NOT mean:** the alert cannot prove that a specific VIP
stopped being advertised, that the upstream router (ToR) installed or
lost the route, or that clients lost reachability. It never fires on
clusters without BGP VIP management, and a family with no configured
peers stays UNKNOWN.

**Diagnosis — in this order:**

1. **Is telemetry healthy?** Missing data is unknown, not down and not
   recovery. Check `BGPVIPMetricsCollectorFailed` (below), the
   `TargetDown` alert for `job="frr-k8s-master-monitor"`, and
   `frrk8s_scrape_success{collector="bgp"}`.
2. **Why does the proof gate hold?**
   `openshift_network_operator_bgp_vip_proof_info{reason}` per node:
   `ok`, `missing`, `invalid-proof`, `stale`, `future-dated`,
   `identity-mismatch`. A delete-and-recreate of the bgp-vip
   FRRConfiguration shows as `identity-mismatch` until every node
   reapplies it. If the gauges are absent entirely, the CNO bridge is
   not publishing: the alert is suppressed and that is a CNO-side
   investigation.
3. **What sessions are expected?** `oc get bgpvipconfig cluster -o yaml`
   (`spec.defaultPeers`) and the rendered
   `oc -n openshift-frr-k8s get frrconfiguration bgp-vip -o yaml`.
4. **What do the nodes observe?**
   `oc -n openshift-frr-k8s exec ds/frr-k8s -- vtysh -c 'show bgp summary json'`
   and `oc get frrnodestate <node> -o yaml`
   (`status.appliedRevisions`, `status.currentProofValid`,
   `status.probeTime`). The session series carry `node` and `peer`
   labels: confirm whether the failure is one peer, one node, or all
   sessions of the family.
5. **Only after peering is the confirmed failure:** verify the data path
   out of band — the ToR's received routes for the VIP prefixes and an
   API/ingress reachability probe. These are outside what this alert
   can claim.

**Recovery:** the alert clears only when the condition stops holding —
a positive Established observation for an expected pair, a widening
proof gap, or telemetry loss. A clear during a telemetry outage means
unknown, not recovered.

## BGPVIPMetricsCollectorFailed

**Meaning:** on the `node` named in the alert, the frr-metrics collector
cannot read or parse FRR state through the companion's hostPath socket
(`frrk8s_scrape_success{collector="bgp"} == 0` for 5 minutes) while the
scrape target itself stays up.

**Impact:** session-loss alerts cannot observe session state while this
fires; treat their silence as unknown, not as recovery.

**Diagnosis:** inspect the companion pod on that node
(`oc -n openshift-frr-k8s logs <pod> -c frr-metrics`) for the
`failed to fetch BGP neighbors from FRR` error, check the static frr-k8s
pod health on that node (`FRRNodeState`, `lastReloadResult`), and
confirm the scrape target still reports `up == 1` (lost targets are
`TargetDown`'s domain). The collector recovers when the gauge returns
to 1.
