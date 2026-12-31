# Makefile — single entry point. Each target delegates to a script under hack/,
# so machines without make can run the same script directly (see
# docs/development.md). Development tools are pinned in tools/go.mod.

CONTAINER_TOOL ?= $(shell command -v podman >/dev/null 2>&1 && echo podman || echo docker)
# Minimum supported Kubernetes version (roadmap D11: user chose 1.28 at the
# entry of Block 5). The CI matrix tests 1.28.3 and 1.35.0.
ENVTEST_K8S_VERSION ?= 1.28.3
export ENVTEST_K8S_VERSION
# controller-runtime version that go.mod must resolve to.
CONTROLLER_RUNTIME_VERSION ?= v0.25.3

.PHONY: build cli cli-dist lint test coverage e2e verify-crds verify-deps generate manifests image demo install-yaml

build:
	./hack/build.sh

cli:
	./hack/build-cli.sh

cli-dist:
	./hack/build-cli.sh --dist $(if $(VERSION),--version "$(VERSION)") $(if $(OUTPUT_DIR),--out "$(OUTPUT_DIR)")

lint:
	./hack/lint.sh

test:
	./hack/test.sh

coverage:
	./hack/coverage.sh

e2e:
	./hack/e2e.sh

verify-crds:
	./hack/verify-crds.sh

verify-deps:
	./hack/verify-deps.sh $(CONTROLLER_RUNTIME_VERSION)

generate:
	./hack/generate.sh

manifests:
	./hack/manifests.sh

image:
	./hack/image.sh $(CONTAINER_TOOL)

demo:
	./hack/demo.sh

install-yaml:
	@if [ -z "$(MANAGER_IMAGE)" ] || [ -z "$(STAGER_IMAGE)" ]; then \
		echo "usage: make install-yaml MANAGER_IMAGE=<ref@sha256:...> STAGER_IMAGE=<ref@sha256:...> [WORKERD_IMAGE=...] [WORKERD_IMAGE_CHANNELS=...] [API_CIDR=...] [CREDENTIALS_SECRET_NAMESPACE=...] [PURGE_DEADLINE=...] [REGISTRY_CA_CONFIGMAP=...] [REGISTRY_CA_KEY=...] [ALLOWED_BEARER_REALMS=...] [REPLICAS=...] [OUTPUT_DIR=...]" >&2; \
		exit 1; \
	fi
	./hack/render-install.sh \
		--manager-image "$(MANAGER_IMAGE)" \
		--stager-image "$(STAGER_IMAGE)" \
		$(if $(WORKERD_IMAGE),--workerd-image "$(WORKERD_IMAGE)") \
		$(if $(WORKERD_IMAGE_CHANNELS),--workerd-image-channels "$(WORKERD_IMAGE_CHANNELS)") \
		$(if $(API_CIDR),--api-cidr "$(API_CIDR)") \
		$(if $(CREDENTIALS_SECRET_NAMESPACE),--credentials-secret-namespace "$(CREDENTIALS_SECRET_NAMESPACE)") \
		$(if $(PURGE_DEADLINE),--purge-deadline "$(PURGE_DEADLINE)") \
		$(if $(REGISTRY_CA_CONFIGMAP),--registry-ca-configmap "$(REGISTRY_CA_CONFIGMAP)") \
		$(if $(REGISTRY_CA_KEY),--registry-ca-key "$(REGISTRY_CA_KEY)") \
		$(if $(ALLOWED_BEARER_REALMS),--allowed-bearer-realms "$(ALLOWED_BEARER_REALMS)") \
		$(if $(REPLICAS),--replicas "$(REPLICAS)") \
		$(if $(OUTPUT_DIR),--output-dir "$(OUTPUT_DIR)")
