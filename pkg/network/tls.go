package network

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	configv1 "github.com/openshift/api/config/v1"
	apifeatures "github.com/openshift/api/features"
	"github.com/openshift/cluster-network-operator/pkg/bootstrap"
	cnoclient "github.com/openshift/cluster-network-operator/pkg/client"
	"github.com/openshift/cluster-network-operator/pkg/hypershift"
	openshifttls "github.com/openshift/controller-runtime-common/pkg/tls"
	"github.com/openshift/library-go/pkg/crypto"
	"github.com/openshift/library-go/pkg/operator/configobserver/featuregates"
	"k8s.io/apimachinery/pkg/types"
)

const (
	// UseTLSProfileKey is the template data key indicating whether to use the cluster TLS profile
	UseTLSProfileKey = "UseTLSProfile"
	// TLSMinVersionKey is the template data key for the minimum TLS version
	TLSMinVersionKey = "TLSMinVersion"
	// TLSCipherSuitesKey is the template data key for the comma-separated cipher suites
	TLSCipherSuitesKey = "TLSCipherSuites"
	// TLSCurvePreferencesKey is the template data key for the comma-separated curve IDs
	TLSCurvePreferencesKey = "TLSCurvePreferences"
	// NginxTLSProtocolsKey is the template data key for NGINX ssl_protocols directive
	NginxTLSProtocolsKey = "NginxTLSProtocols"
	// NginxTLSCiphersKey is the template data key for NGINX ssl_ciphers directive
	NginxTLSCiphersKey = "NginxTLSCiphers"
	// NginxTLSCurvesKey is the template data key for NGINX ssl_ecdh_curve directive
	NginxTLSCurvesKey = "NginxTLSCurves"
)

// addTLSInfoToRenderData adds TLS-related template data to the render data.
// It converts OpenSSL cipher names (from TLSProfile.Spec.Ciphers) to IANA format for Go components,
// and also adds NGINX-specific parameters using the original OpenSSL names.
func addTLSInfoToRenderData(data map[string]any, bootstrapResult *bootstrap.BootstrapResult, respectAdherence bool) {
	if respectAdherence && !crypto.ShouldHonorClusterTLSProfile(bootstrapResult.TLSProfile.Adherence) {
		data[UseTLSProfileKey] = false
		return
	}

	// Convert OpenSSL cipher names to IANA names for Go components (kube-rbac-proxy, controller-runtime, etc.)
	var ianaCiphers []string
	for _, cipher := range bootstrapResult.TLSProfile.Spec.Ciphers {
		// First try as IANA name directly (in case of custom profiles with IANA names)
		if _, err := crypto.CipherSuite(cipher); err == nil {
			ianaCiphers = append(ianaCiphers, cipher)
			continue
		}

		// Try converting from OpenSSL name to IANA name
		converted := crypto.OpenSSLToIANACipherSuites([]string{cipher})
		if len(converted) > 0 {
			ianaCiphers = append(ianaCiphers, converted...)
		}
		// If conversion fails, silently drop the cipher (it's unsupported by Go's crypto/tls).
		// The library-go OpenSSLToIANACipherSuites function already logs dropped ciphers at V(4).
	}

	// Add Go-style TLS parameters (IANA cipher names, comma-separated)
	data[TLSMinVersionKey] = bootstrapResult.TLSProfile.Spec.MinTLSVersion
	data[TLSCipherSuitesKey] = strings.Join(ianaCiphers, ",")
	data[TLSCurvePreferencesKey] = strings.Join(tlsGroupsToCurveIDs(bootstrapResult.TLSProfile.Spec.Groups), ",")

	// Add NGINX-style TLS parameters (OpenSSL cipher names, colon-separated)
	data[NginxTLSProtocolsKey] = convertTLSVersionToNginx(bootstrapResult.TLSProfile.Spec.MinTLSVersion)
	data[NginxTLSCiphersKey] = strings.Join(bootstrapResult.TLSProfile.Spec.Ciphers, ":")
	data[NginxTLSCurvesKey] = tlsGroupsToNginxCurves(bootstrapResult.TLSProfile.Spec.Groups)

	data[UseTLSProfileKey] = true
}

// GetTLSProfile fetches the TLS profile from either the APIServer (standalone) or HostedControlPlane (HyperShift)
func GetTLSProfile(ctx context.Context, client cnoclient.Client, hcp *hypershift.HostedControlPlane, featureGates featuregates.FeatureGate) (bootstrap.TLSProfile, error) {
	// For HyperShift, read TLS profile from the already-parsed HostedControlPlane
	if hcp != nil {
		if hcp.APIServerSpec == nil {
			// No APIServer spec, use defaults
			return toTLSProfile(&configv1.APIServerSpec{}, featureGates)
		}
		return toTLSProfile(hcp.APIServerSpec, featureGates)
	}

	// For non-HyperShift, read from APIServer CR in the default cluster
	apiServer := &configv1.APIServer{}
	if err := client.Default().CRClient().Get(ctx, types.NamespacedName{Name: openshifttls.APIServerName}, apiServer); err != nil {
		return bootstrap.TLSProfile{}, fmt.Errorf("failed to fetch apiserver.config.openshift.io/%s: %w", openshifttls.APIServerName, err)
	}

	return toTLSProfile(&apiServer.Spec, featureGates)
}

func toTLSProfile(apiServerSpec *configv1.APIServerSpec, featureGates featuregates.FeatureGate) (bootstrap.TLSProfile, error) {
	profileSpec, err := openshifttls.GetTLSProfileSpec(apiServerSpec.TLSSecurityProfile)
	if err != nil {
		return bootstrap.TLSProfile{}, fmt.Errorf("failed to get TLS profile spec: %w", err)
	}

	// TLS 1.3 cipher suites are not configurable in Go - all TLS 1.3 ciphers are always enabled.
	// Clear the cipher list for TLS 1.3 as some components are strict and fail if ciphers are provided with min version 1.3.
	if profileSpec.MinTLSVersion == configv1.VersionTLS13 {
		profileSpec.Ciphers = nil
	}

	// The predefined TLS profiles carry default groups regardless of the
	// feature gate, so drop them unless TLSGroupPreferences is enabled to
	// avoid rendering curve settings.
	fgExists := slices.Contains(featureGates.KnownFeatures(), apifeatures.FeatureGateTLSGroupPreferences)
	if !fgExists || !featureGates.Enabled(apifeatures.FeatureGateTLSGroupPreferences) {
		profileSpec.Groups = nil
	}

	return bootstrap.TLSProfile{
		Spec:      profileSpec,
		Adherence: apiServerSpec.TLSAdherence,
	}, nil
}

// convertTLSVersionToNginx converts OpenShift TLS version to NGINX ssl_protocols format
func convertTLSVersionToNginx(version configv1.TLSProtocolVersion) string {
	switch version {
	case configv1.VersionTLS10:
		return "TLSv1 TLSv1.1 TLSv1.2 TLSv1.3"
	case configv1.VersionTLS11:
		return "TLSv1.1 TLSv1.2 TLSv1.3"
	case configv1.VersionTLS12:
		return "TLSv1.2 TLSv1.3"
	case configv1.VersionTLS13:
		return "TLSv1.3"
	default:
		// Default to TLS 1.2 and 1.3 for unknown versions
		return "TLSv1.2 TLSv1.3"
	}
}

// tlsGroupsToNginxCurves converts OpenShift TLS groups to NGINX ssl_ecdh_curve format.
func tlsGroupsToNginxCurves(groups []configv1.TLSGroup) string {
	// In FIPS mode, nginx uses the OpenSSL FIPS provider. By default, the provider offers only
	// FIPS-approved groups, so non-approved ones are omitted. When the TLS profile carries groups,
	// the rendered ssl_ecdh_curve overrides those defaults. If there's any non-approved groups,
	// the provider rejects the groups list, and nginx fails to start. So we must explicitly filter
	// non-FIPS-approved groups.
	if crypto.IsFIPSEnabled() {
		groups = crypto.FIPSApprovedTLSGroups(groups)
	}

	curves := make([]string, len(groups))
	for i, group := range groups {
		curves[i] = string(group)
	}
	return strings.Join(curves, ":")
}

func tlsGroupsToCurveIDs(groups []configv1.TLSGroup) []string {
	curveIDs, _ := crypto.TLSGroupsToCurvePreferences(groups)
	curves := make([]string, len(curveIDs))
	for i, id := range curveIDs {
		curves[i] = strconv.Itoa(int(id))
	}

	return curves
}
