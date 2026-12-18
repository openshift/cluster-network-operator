# Network configuration for localnet user-defined networks

ClusterUserDefinedNetwork (CUDN) Localnet networks can describe the network
configuration that OVN-Kubernetes serves to workloads through its DHCP
responder, for example to KubeVirt virtual machines:

| Field           | Constraints                                     |
|-----------------|-------------------------------------------------|
| `gateways`      | 1 or 2 IPs; when 2 are set, one per IP family   |
| `dnsServers`    | Up to 16 IPs                                    |
| `searchDomains` | List of DNS search domains                      |
| `routes`        | Up to 100 `{prefix: CIDR, nexthop: IP}` entries |
| `ntp`           | NTP server                                      |

Like the rest of the `localnet` section, these fields are immutable.

CNO installs the CRD from `bindata/network/ovn-kubernetes/common/001-crd.yaml`.
Updating the OVN-Kubernetes image alone does not change the schema. The fields
are not behind a feature gate.
