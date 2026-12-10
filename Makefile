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
# Manifests checked against a real API server.
VALIDATE ?= testdata/storage testdata/kafka

.PHONY: build test lint kind-up kind-validate kind-down

build:
	$(GO) build -o bin/bonded ./cmd/bonded

test:
	$(GO) test ./...

lint:
	golangci-lint run ./...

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

# Loads Bonded's CRD, provider-aws's and Strimzi's into a real API server, then
# server-side dry-runs the manifests. Unknown fields fail (strict
# validation), so this also checks the provider field names Bonded reads.
kind-validate: kind-up .cache/crds-$(PROVIDER_AWS) .cache/strimzi-$(STRIMZI)
	kubectl --context kind-$(CLUSTER) apply -f config/crd/
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/crds-$(PROVIDER_AWS)/,$(addsuffix .yaml,$(PROVIDER_CRDS)))
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/strimzi-$(STRIMZI)/,$(addsuffix .yaml,$(STRIMZI_CRDS)))
	kubectl --context kind-$(CLUSTER) wait --for condition=established crd --all --timeout=60s
	for d in $(VALIDATE); do kubectl --context kind-$(CLUSTER) apply -f $$d/00-boundary.yaml || exit 1; done
	kubectl --context kind-$(CLUSTER) apply --dry-run=server -R $(addprefix -f ,$(VALIDATE))

kind-down:
	kind delete cluster --name $(CLUSTER)
