all: build
.PHONY: all

# Include the library makefile
include $(addprefix ./vendor/github.com/openshift/build-machinery-go/make/, \
	golang.mk \
	targets/openshift/deps-gomod.mk \
	targets/openshift/operator/profile-manifests.mk \
)

# This will include additional actions on the update and verify targets to ensure that profile patches are applied
# to manifest files
# $0 - macro name
# $1 - target name
# $2 - profile patches directory
# $3 - manifests directory
$(call add-profile-manifests,manifests,./profile-patches,./manifests)

# Run core verification and all self contained tests.
#
# Example:
#   make check
check: | verify test-unit golangci-lint
.PHONY: check

golangci-lint:
	golangci-lint run --verbose --print-resources-usage --modules-download-mode=vendor --timeout=5m0s
	cd test/e2e && golangci-lint run --verbose --modules-download-mode=mod --timeout=5m0s ./...
	cd openshift-tests-ext && golangci-lint run --verbose --modules-download-mode=mod --timeout=5m0s ./...
.PHONY: golangci-lint

# Rule unit tests for the BGP VIP session-loss alert (OPNET-838). promtool
# comes from https://github.com/prometheus/prometheus/releases. The fixture
# pkg/network/testdata/bgp-vip-alerts/rules.prom.yml is generated from
# bindata/network/frr-k8s/alert-rules.yaml by TestRenderBGPVIPAlertRuleGolden
# (go test ./pkg/network -run TestRenderBGPVIPAlertRuleGolden -args -update-golden).
test-bgp-vip-alerts:
	@if command -v promtool >/dev/null 2>&1; then \
		promtool check rules pkg/network/testdata/bgp-vip-alerts/rules.prom.yml && \
		promtool test rules pkg/network/testdata/bgp-vip-alerts/rules_test.yml; \
	else \
		echo "promtool not found; skipping the BGP VIP alert rule tests"; \
	fi
.PHONY: test-bgp-vip-alerts

install.tools:
	curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh | bash -s -- -b ${GOPATH}/bin
.PHONY: install.tools

.PHONY: update-codegen
update-codegen:
	hack/update-codegen.sh

.PHONY: verify-update-codegen
verify-update-codegen: update-codegen
	git diff --exit-code

.PHONY: verify-e2e-go-mod
verify-e2e-go-mod:
	./openshift-tests-ext/hack/check-go-mod-consistency.sh

.PHONY: verify
verify: verify-update-codegen verify-e2e-go-mod

clean:
	$(RM) cluster-network-operator cluster-network-check-endpoints cluster-network-check-target
.PHONY: clean

.PHONY: build-e2e-tests
build-e2e-tests:
	@echo "Building cluster-network-operator-tests-ext binary..."
	$(MAKE) -C openshift-tests-ext build

GO_TEST_PACKAGES :=./pkg/... ./cmd/...
