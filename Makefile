# go from PATH, or the toolchain in ~/.local/go.
GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/.local/go/bin/go)
CLUSTER ?= bonded
# provider-aws release whose CRDs the test manifests are checked against.
PROVIDER_AWS ?= v2.10.0
PROVIDER_CRDS := s3.aws.upbound.io_buckets s3.aws.upbound.io_bucketreplicationconfigurations \
	s3.aws.m.upbound.io_buckets s3.aws.m.upbound.io_bucketreplicationconfigurations \
	rds.aws.upbound.io_instances rds.aws.m.upbound.io_instances \
	rds.aws.upbound.io_dbinstanceautomatedbackupsreplications \
	rds.aws.m.upbound.io_dbinstanceautomatedbackupsreplications \
	kafka.aws.upbound.io_clusters kafka.aws.m.upbound.io_clusters \
	kafka.aws.upbound.io_serverlessclusters kafka.aws.m.upbound.io_serverlessclusters \
	kafka.aws.upbound.io_replicators kafka.aws.m.upbound.io_replicators
# Strimzi release whose CRDs the Kafka manifests are checked against.
STRIMZI ?= 1.3.1
STRIMZI_CRDS := 040-Crd-kafka 041-Crd-kafkaconnect 043-Crd-kafkatopic 047-Crd-kafkaconnector 048-Crd-kafkamirrormaker2
# OpenTelemetry operator release whose CRDs the telemetry manifests are checked against.
OTEL_OPERATOR ?= v0.165.0
OTEL_CRDS := opentelemetry.io_opentelemetrycollectors opentelemetry.io_instrumentations
# Envoy AI Gateway release, and the Envoy Gateway release it builds on,
# whose CRDs the model gateway manifests are checked against.
AI_GATEWAY ?= v1.3.0
AI_GATEWAY_CRDS := aigatewayroutes aiservicebackends backendsecuritypolicies mcproutes
ENVOY_GATEWAY ?= v1.10.0
# Cilium and Istio releases whose CRDs the egress policies are checked against.
CILIUM ?= v1.20.2
CILIUM_CRDS := ciliumnetworkpolicies ciliumclusterwidenetworkpolicies
ISTIO ?= 1.32.0
# Terraform checked against the Snowflake provider's schema.
TF_VALIDATE ?= testdata/snowflake/terraform/snowflake
# Manifests checked against a real API server.
VALIDATE ?= testdata/storage testdata/kafka testdata/telemetry testdata/models testdata/egress testdata/snowflake examples/demo
# Applied for real first, so the dry run has its namespaces: namespace
# files, then the rest of each directory's 00- files.
NAMESPACES := $(wildcard $(addsuffix /00-namespaces.yaml,$(VALIDATE)) $(addsuffix /*/00-namespaces.yaml,$(VALIDATE)))
SETUP := $(NAMESPACES) $(filter-out $(NAMESPACES),$(wildcard $(addsuffix /00-*.yaml,$(VALIDATE)) $(addsuffix /*/00-*.yaml,$(VALIDATE))))

.PHONY: build test lint demo gif kind-up kind-validate kind-down tf-validate

build:
	$(GO) build -o bin/bonded ./cmd/bonded

test:
	$(GO) test ./...

lint:
	golangci-lint run ./...

# Exits 2: rag-london stays in the UK, rag-leaky does not.
demo: build
	./bin/bonded check -f examples/demo

# Redraws the README's GIF from a real run of the demo.
gif: build
	$(GO) -C hack/demo-gif run . -root ../.. -o ../../docs/demo.gif

kind-up:
	kind get clusters | grep -qx $(CLUSTER) || kind create cluster --name $(CLUSTER) --wait 120s

.cache/crds-$(PROVIDER_AWS):
	mkdir -p $@
	for c in $(PROVIDER_CRDS); do curl -fsSL -o $@/$$c.yaml \
		https://raw.githubusercontent.com/crossplane-contrib/provider-upjet-aws/$(PROVIDER_AWS)/package/crds/$$c.yaml || exit 1; done

.cache/strimzi-$(STRIMZI):
	mkdir -p $@
	for c in $(STRIMZI_CRDS); do curl -fsSL -o $@/$$c.yaml \
		https://raw.githubusercontent.com/strimzi/strimzi-kafka-operator/$(STRIMZI)/packaging/install/cluster-operator/$$c.yaml || exit 1; done

.cache/otel-operator-$(OTEL_OPERATOR):
	mkdir -p $@
	for c in $(OTEL_CRDS); do curl -fsSL -o $@/$$c.yaml \
		https://raw.githubusercontent.com/open-telemetry/opentelemetry-operator/$(OTEL_OPERATOR)/config/crd/bases/$$c.yaml || exit 1; done

.cache/ai-gateway-$(AI_GATEWAY):
	mkdir -p $@
	for c in $(AI_GATEWAY_CRDS); do curl -fsSL -o $@/aigateway.envoyproxy.io_$$c.yaml \
		https://raw.githubusercontent.com/envoyproxy/ai-gateway/$(AI_GATEWAY)/manifests/charts/ai-gateway-crds-helm/templates/aigateway.envoyproxy.io_$$c.yaml || exit 1; done
	curl -fsSL -o $@/gateway.envoyproxy.io_backends.yaml \
		https://raw.githubusercontent.com/envoyproxy/gateway/$(ENVOY_GATEWAY)/charts/gateway-helm/charts/crds/crds/generated/gateway.envoyproxy.io_backends.yaml

.cache/cilium-$(CILIUM):
	mkdir -p $@
	for c in $(CILIUM_CRDS); do curl -fsSL -o $@/$$c.yaml \
		https://raw.githubusercontent.com/cilium/cilium/$(CILIUM)/pkg/k8s/apis/cilium.io/client/crds/v2/$$c.yaml || exit 1; done

.cache/istio-$(ISTIO):
	mkdir -p $@
	curl -fsSL -o $@/crd-all.gen.yaml \
		https://raw.githubusercontent.com/istio/istio/$(ISTIO)/manifests/charts/base/files/crd-all.gen.yaml

# Loads Bonded's CRD and those of provider-aws, Strimzi, the OpenTelemetry
# operator, Envoy AI Gateway, Cilium and Istio into a real API server,
# then server-side dry-runs the manifests.
# Unknown fields fail (strict validation), so this also checks the field
# names Bonded reads.
kind-validate: kind-up .cache/crds-$(PROVIDER_AWS) .cache/strimzi-$(STRIMZI) .cache/otel-operator-$(OTEL_OPERATOR) .cache/ai-gateway-$(AI_GATEWAY) .cache/cilium-$(CILIUM) .cache/istio-$(ISTIO)
	kubectl --context kind-$(CLUSTER) apply -f config/crd/
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/crds-$(PROVIDER_AWS)/,$(addsuffix .yaml,$(PROVIDER_CRDS)))
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/strimzi-$(STRIMZI)/,$(addsuffix .yaml,$(STRIMZI_CRDS)))
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/otel-operator-$(OTEL_OPERATOR)/,$(addsuffix .yaml,$(OTEL_CRDS)))
	kubectl --context kind-$(CLUSTER) apply --server-side -f .cache/ai-gateway-$(AI_GATEWAY)/
	kubectl --context kind-$(CLUSTER) apply --server-side -f .cache/cilium-$(CILIUM)/ -f .cache/istio-$(ISTIO)/
	kubectl --context kind-$(CLUSTER) wait --for condition=established crd --all --timeout=60s
	kubectl --context kind-$(CLUSTER) apply $(addprefix -f ,$(SETUP))
	kubectl --context kind-$(CLUSTER) apply --dry-run=server -R $(addprefix -f ,$(VALIDATE))

kind-down:
	kind delete cluster --name $(CLUSTER)

# Checks the Terraform against the providers' schemas, so the attribute
# names Bonded reads are real. Providers are cached under .cache.
tf-validate:
	for d in $(TF_VALIDATE); do \
		TF_DATA_DIR=$(CURDIR)/.cache/terraform/$$(echo $$d | tr / _) terraform -chdir=$$d init -backend=false -input=false >/dev/null && \
		TF_DATA_DIR=$(CURDIR)/.cache/terraform/$$(echo $$d | tr / _) terraform -chdir=$$d validate || exit 1; done
