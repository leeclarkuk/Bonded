# go from PATH, or the toolchain in ~/.local/go.
GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/.local/go/bin/go)
CLUSTER ?= bonded
# provider-aws release whose CRDs the test manifests are checked against.
PROVIDER_AWS ?= v2.10.0
PROVIDER_CRDS := s3.aws.upbound.io_buckets s3.aws.upbound.io_bucketreplicationconfigurations \
	s3.aws.m.upbound.io_buckets s3.aws.m.upbound.io_bucketreplicationconfigurations \
	rds.aws.upbound.io_instances rds.aws.m.upbound.io_instances \
	rds.aws.upbound.io_dbinstanceautomatedbackupsreplications \
	rds.aws.m.upbound.io_dbinstanceautomatedbackupsreplications
# Manifests checked against a real API server.
VALIDATE ?= testdata/storage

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

# Loads Bonded's CRD and provider-aws's into a real API server, then
# server-side dry-runs the manifests. Unknown fields fail (strict
# validation), so this also checks the provider field names Bonded reads.
kind-validate: kind-up .cache/crds-$(PROVIDER_AWS)
	kubectl --context kind-$(CLUSTER) apply -f config/crd/
	kubectl --context kind-$(CLUSTER) apply --server-side $(addprefix -f .cache/crds-$(PROVIDER_AWS)/,$(addsuffix .yaml,$(PROVIDER_CRDS)))
	kubectl --context kind-$(CLUSTER) wait --for condition=established crd --all --timeout=60s
	for d in $(VALIDATE); do kubectl --context kind-$(CLUSTER) apply -f $$d/00-boundary.yaml || exit 1; done
	kubectl --context kind-$(CLUSTER) apply --dry-run=server -R $(addprefix -f ,$(VALIDATE))

kind-down:
	kind delete cluster --name $(CLUSTER)
