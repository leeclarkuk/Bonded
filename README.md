# Bonded

A DataBoundary names the regions an AI stack's data may live in. Bonded
follows every path a prompt, an embedding or a document can take out of the
stack, from the manifests alone, and fails if any of them ends outside
those regions.

![bonded check on the demo: rag-leaky sends data to the US and Dublin three ways, rag-london keeps it in the UK](docs/demo.gif)

```
$ bonded check -f examples/demo
✗ DataBoundary/rag-leaky/uk-only "prompts, embeddings and documents stay in the UK": 3 path(s) leave GB
  Egress     all data reach Bucket/leaky-vectors-dr in aws/us-east-1 (US)
             via StatefulSet/rag-leaky/qdrant → [ConfigMap qdrant/production.yaml] Bucket/leaky-vectors-backup → [replication BucketReplicationConfiguration/leaky-vectors-dr] Bucket/leaky-vectors-dr
  Egress     all data reach Cluster/msk-dublin in aws/eu-west-1 (IE)
             via Deployment/rag-leaky/ingest → [env KAFKA_BOOTSTRAP_SERVERS] Kafka/rag-leaky/rag → [KafkaMirrorMaker2/rag-leaky/dr: documents] Cluster/msk-dublin
  Egress     prompts, documents, telemetry reach api.honeycomb.io in US
             via Deployment/rag-leaky/chat → [env OTEL_EXPORTER_OTLP_ENDPOINT] OpenTelemetryCollector/rag-leaky/otel → [traces exporter otlphttp/apm] api.honeycomb.io
✓ DataBoundary/rag-london/uk-only keeps its data in GB (4 workload(s) followed)
```

Both stacks run in eu-west-2 (London). Apart from their names they differ
in three files. In rag-leaky the trace exporter sends prompts to a US
endpoint, the vector store's backup bucket replicates to us-east-1, and a
MirrorMaker 2 job copies the documents topic to an MSK cluster in Dublin.
In rag-london the same three go to Tempo in the cluster, a second London
bucket and an MSK cluster in London.

Both stacks have the same egress policy: pods reach each other, cluster DNS
and the VPC, and the collector exports over HTTPS. It blocks none of the
three paths. A rule that allows port 443 doesn't say where the data lands.

Gateways enforce residency on the model call. The other paths are easier to
miss, and they're the ones above. Bonded reads them from the same manifests
the stack is deployed from, so the answer to "where does our data go?"
comes from the config, not from a contract.

## How it works

1. Bonded reads every manifest under `-f`, and any Terraform beside them.
2. It builds a graph. Nodes are places data rests or passes through:
   workloads, topics, buckets, databases, collectors, gateways, Snowflake
   accounts and hosts outside the cluster. Edges are flows, each labelled
   with the data it carries: prompts, embeddings, documents or telemetry.
3. It places every node: from the boundary's `spec.endpoints`, the cluster,
   the region on a Crossplane resource or in Terraform, the region in an
   AWS, Google Cloud or Snowflake host name, and a table of SaaS endpoints.
   It never looks anything up on the network.
4. It removes the flows an egress policy is known to block, and nothing
   else.
5. It walks from every workload in the boundary's scope, and reports each
   place outside the boundary that data reaches, with the path, and each
   place it can't place.

A workload is assumed to hold every class of data, and a path is removed
only on proof, so a result is an upper bound: Bonded can report a path a
stack never uses. What it can't see in the manifests is listed under
[What a result means](#what-a-result-means).

## The API

```yaml
apiVersion: bonded.dev/v1alpha1
kind: DataBoundary
metadata: {name: uk-only, namespace: rag}
spec:
  description: prompts, embeddings and documents stay in the UK
  regions: [GB]                  # or by name: aws/eu-west-2, azure/uksouth, gcp/europe-west2
  cluster: {region: aws/eu-west-2}
  scope:
    namespaces: [rag]            # defaults to the DataBoundary's own
  endpoints:                     # hosts Bonded can't place by itself
    - {host: llm.internal.example.co.uk, region: aws/eu-west-2}
  exceptions:                    # paths that leave on purpose, with the reason on record
    - {to: api.eu1.honeycomb.io, data: [telemetry], reason: metrics only}
  requireEgressPolicy: true      # fail on open egress, not just report it
```

A country code allows every region Bonded knows in that country. Kubernetes
manifests don't say where the cluster is, so the boundary does.

The CRD is in [config/crd](config/crd).

## What Bonded follows

**From a workload to storage.** A workload reaches a bucket when its
configuration names it: an env value, a command-line argument, or any value
in a ConfigMap or Secret it reads (through env, envFrom or a volume). An
`s3://` URI or S3 ARN for a bucket that isn't in the manifests is
Unresolved. A workload reaches an RDS instance when it reads the instance's
connection secret (`writeConnectionSecretToRef`), which is where Crossplane
writes the endpoint and password.

**From storage onwards**, read from Crossplane's provider-aws resources,
cluster-scoped (`s3.aws.upbound.io`, `rds.aws.upbound.io`) and namespaced
(`s3.aws.m.upbound.io`, `rds.aws.m.upbound.io`):

- each enabled rule of a `BucketReplicationConfiguration`, to its
  destination bucket;
- an `Instance`'s read replicas (`replicateSourceDb`);
- a `DBInstanceAutomatedBackupsReplication`, which copies an instance's
  backups to another region.

Each is placed at its `spec.forProvider.region`. A bucket or instance with
no region is Unresolved.

**Kafka.** Strimzi clusters (`kafka.strimzi.io/v1`) are in the cluster's
region. MSK clusters (`Cluster` and `ServerlessCluster` in provider-aws) are
at their `forProvider.region`. A workload reaches a cluster when its
configuration names a bootstrap or brokers address: a Strimzi service, or an
MSK broker host, which Bonded matches to the cluster by name. From a cluster
Bonded follows:

- each `KafkaMirrorMaker2` mirror, from its source to the target. The report
  names the `KafkaTopic`s the mirror's `topicsPattern` selects, less
  `topicsExcludePattern`;
- each MSK `Replicator`, from source to target. A cluster named by an ARN
  that isn't in the manifests is placed by the region in the ARN;
- each sink `KafkaConnector`, from its `KafkaConnect`'s cluster to the
  buckets and hosts in its config. A bucket that isn't in the manifests is
  placed by the connector's `s3.region` or `aws.region`. A schema registry
  gets schemas, not records, so its URL is skipped. A MirrorMaker 2 source
  connector is followed from its source cluster to its target. Other source
  connectors bring data in, so they're skipped.

**Telemetry.** Traces and logs can hold prompts, completions and retrieved
documents. Metrics hold telemetry only. A workload reaches a collector or a
tracing backend through:

- `OTEL_EXPORTER_OTLP_ENDPOINT` and the per-signal `_TRACES_`, `_LOGS_` and
  `_METRICS_` variables;
- the OpenTelemetry operator's sidecar (`sidecar.opentelemetry.io/inject`)
  and auto-instrumentation (`instrumentation.opentelemetry.io/inject-*`,
  read from the `Instrumentation`'s exporter endpoint);
- Langfuse and LangSmith settings, including the vendor's default host when
  tracing is switched on and no host is set;
- a collector's `filelog` receiver, which reads every pod's logs.

Bonded reads each collector's config, from an `OpenTelemetryCollector` or a
ConfigMap a workload mounts, and follows every pipeline to its exporters.
An in-cluster endpoint is followed through its Service to the workloads its
selector matches, so a collector that forwards to another collector is
followed to the end. An endpoint whose Service isn't in the manifests, or
has no selector, is Unresolved: a collector Bonded can't see could send
data anywhere.

No processor is taken to remove prompts. They can sit in span attributes,
span events and log bodies under several conventions, and config can't
prove every one is gone. If a pipeline relies on redaction, accept the path
with an exception that says so:

```yaml
exceptions:
  - to: api.eu1.honeycomb.io
    data: [prompt, document, telemetry]
    reason: redaction processor keeps only http.* attributes; reviewed 2026-12
```

**Model endpoints.** A model call carries prompts, documents and
embeddings. Bonded follows it from:

- an Envoy AI Gateway `AIGatewayRoute`, rule by rule, through each
  `AIServiceBackend` to its Envoy Gateway `Backend` (an `fqdn` or `ip`
  endpoint) or to an in-cluster `InferencePool`, and an `MCPRoute` to its
  backends;
- a LiteLLM `model_list` in a ConfigMap a workload mounts, by provider:
  Bedrock by `aws_region_name` or `aws_bedrock_runtime_endpoint`, Vertex AI
  by `vertex_location`, anything else by `api_base` or the provider's
  default host. `os.environ/` values are read from the workload's env;
- OpenAI, Anthropic and Azure OpenAI SDKs called directly, by their base
  URL variable, or the provider's default host when only the API key is
  set.

A Bedrock backend in London can still run a model somewhere else. A
cross-region inference profile (`eu.`, `us.`, `apac.`, `global.` and the
rest) sends the request to any region in its geography, so it is placed
there, not in the backend's region. The model comes from the rule's
`x-ai-eg-model` header match or the backend's `modelNameOverride`. A rule
that lets the client name the model is Unresolved, because the client can
name a profile. So is an application inference profile, whose ARN doesn't
say which model or regions it uses.

An `AIServiceBackend` has to point at a `Backend`, not a Service, so a
self-hosted model is reached through a `Backend` whose `fqdn` is the
Service's cluster name.

**Egress policy.** A flow is removed only when an egress policy is known
to block it. Bonded reads:

- NetworkPolicy: pod and namespace selectors, and `ipBlock`;
- CiliumNetworkPolicy and CiliumClusterwideNetworkPolicy: `toEndpoints`,
  `toEntities`, `toFQDNs`, `toCIDR`, `toCIDRSet` and `egressDeny`. Cilium
  enforces NetworkPolicy too, so allow rules from both add up, and a deny
  rule wins;
- Istio's `REGISTRY_ONLY` outbound policy, from a `Sidecar` or the `istio`
  ConfigMap, with the hosts of every `ServiceEntry` the namespace can see.
  It counts only when the sidecar is surely injected and no
  `traffic.sidecar.istio.io/exclude*` annotation sends traffic around it.

A host name can't be matched to a CIDR without a DNS lookup, so an
`ipBlock` narrower than `0.0.0.0/0` never blocks a host. A selector on a
label Bonded can't be sure of, such as one a controller adds, never
decides anything. Ports are ignored. If the manifests hold an
AdminNetworkPolicy, which Bonded doesn't read yet, no NetworkPolicy or
Cilium policy removes a flow. Bonded assumes the cluster enforces the
policies it is given, and that the manifests hold every policy that
applies to the stack. The JSON report lists each blocked flow under
`blocked`, with the policies that block it.

**Snowflake.** Snowflake isn't in Kubernetes manifests, so Bonded reads
the Terraform that manages it. Give `-f` a directory with `.tf` files and
Bonded reads them alongside the manifests, one module per directory.

A workload reaches an account through `SNOWFLAKE_ACCOUNT`,
`SNOWFLAKE_HOST`, or a `*.snowflakecomputing.com` URL anywhere in its
config. An account is named by its org-account URL
(`acme-prod.snowflakecomputing.com`), however it is written, so the
workload and the Terraform meet at the same node. From there Bonded
follows, with the snowflakedb/snowflake provider:

- replication: `snowflake_failover_group` and `snowflake_replication_group`
  when they carry databases, shares or listings, `replication` on a
  `snowflake_database`, and the secondaries that replicate from an account;
- sharing: `snowflake_share` accounts, and the accounts and regions a
  `snowflake_listing` manifest targets, which Snowflake fulfils by
  replicating the data;
- storage: external stages and external volumes, to the bucket or
  storage account their URL names.

An account is placed by `spec.endpoints`, by the `snowflake_account`
resource that creates it, or by the region in a locator URL
(`xy12345.eu-west-2.aws.snowflakecomputing.com`). Anything else is
Unresolved: an org-account URL has no region in it. A stage's bucket is
placed from the manifests, an `aws_s3_bucket`, `google_storage_bucket` or
`azurerm_storage_account` in the Terraform, or an S3 access point ARN.

Bonded doesn't run Terraform. Variables take their defaults and any
`terraform.tfvars` or `*.auto.tfvars`, and locals are worked out from
them. A value that comes from state, a data source, another resource or a
module is unknown, and a flow that depends on one is Unresolved. Modules
aren't followed, and Terraform's JSON syntax isn't read.

`make kind-validate` dry-runs the test manifests and the demo against the
CRDs of provider-aws v2.10.0, Strimzi 1.3.1, the OpenTelemetry operator
v0.165.0, Envoy AI Gateway v1.3.0, Envoy Gateway v1.10.0, Cilium v1.20.2
and Istio 1.32.0 on a kind cluster, with strict field validation, so the
field names Bonded reads are real. `make tf-validate` checks the Snowflake
Terraform against the provider's schema, at v2.25.0.

## What a result means

- **Egress**: data reaches somewhere outside the boundary. The report gives
  the classes of data (prompts, embeddings, documents, telemetry) and the
  full path.
- **Unresolved**: Bonded can't place a host, bucket or cluster, so the check
  fails rather than guesses. Place it with `spec.endpoints`.
- **Excepted**: an Egress that an exception accepts. It is reported with its
  reason and doesn't fail the check.
- **OpenEgress**: a workload in scope that no egress policy limits. It
  could send its data anywhere, whatever the manifests say it does. It is
  reported, and fails the check only with `requireEgressPolicy: true`.

Some things are not followed yet. A bucket name that is built at runtime,
rather than written in the manifests, is missed. Aurora clusters, global
databases and snapshot copies are not read. MirrorMaker 2's topic patterns
are Java regexes, which Bonded reads as Go regexes: the common ones mean
the same, and a pattern Go can't read is reported as written. A mirror is
followed even when its pattern matches no `KafkaTopic` in the manifests,
because topics can be created without one. Crossplane composites are read
only as the managed resources they render, so render them first.

## In the cluster: controller, webhook and Argo CD

`bonded controller` runs the same check against the live cluster, as
[Plimsoll](https://github.com/leeclarkuk/Plimsoll) does for agents.

- **Status.** Every DataBoundary gets an `Inside` condition, the count of
  failing findings and the first 20 findings, rechecked on every change
  to a kind Bonded reads and every 30 seconds.

  ```
  $ kubectl get databoundaries -A
  NAMESPACE    NAME      REGIONS   INSIDE   FINDINGS   AGE
  rag-leaky    uk-only   ["GB"]    False    2          5m
  rag-london   uk-only   ["GB"]    True     0          5m
  ```

- **Admission.** In namespaces labelled `bonded.dev/enforce: "true"`, a
  create, update or delete of anything Bonded reads is replayed against
  the cluster as it is, and refused if a boundary would gain an Egress
  path it didn't have, or open egress where it sets
  `requireEgressPolicy`. Cluster-scoped objects, such as legacy Crossplane
  buckets and cluster-wide policies, are always checked. An Unresolved
  finding doesn't refuse a change: in the middle of a sync, what a
  workload points at may not exist yet. The webhook fails closed.

  ```
  admission webhook "changes.bonded.dev" denied the request: bonded:
  creating OpenTelemetryCollector rag-leaky/otel would send data out of its
  boundary: [1] DataBoundary/rag-leaky/uk-only Egress: prompts, documents,
  telemetry reach api.honeycomb.io in US via Deployment/rag-leaky/chat →
  [env OTEL_EXPORTER_OTLP_ENDPOINT] OpenTelemetryCollector/rag-leaky/otel →
  [traces exporter otlphttp/apm] api.honeycomb.io
  ```

- **Argo CD.** [deploy/argocd-health.yaml](deploy/argocd-health.yaml)
  makes a DataBoundary with a path out Degraded, with the worst path as
  the message. Put the boundary in sync wave `-1`, so it is in place
  before the stack it guards; until a workload is deployed it reads as
  Healthy.

Bonded's service account only reads, apart from writing DataBoundary
status. It doesn't read Secrets, so a setting held only in a Secret isn't
seen in the cluster, and Terraform isn't read live: use `bonded check -f`
for those. Workloads and Services that a controller made from another
object are left out, so a cluster reads as its manifests do.
`bonded check --live` gives the same view from the command line.

```sh
make deploy         # builds the image, and runs Bonded in the kind cluster
make e2e            # applies the demo with kubectl: rag-leaky's paths out are refused
make argocd-demo    # Argo CD syncs both stacks from an in-cluster git server
```

In the demo, rag-london syncs and its boundary is Healthy. rag-leaky's
sync fails. For each of its three paths out, Bonded refuses whichever
object would complete the path, in the order Argo CD applies them: here
the US bucket, the collector and the Kafka cluster. None of its data
leaves the UK, and its boundary is Degraded: the chat service sends
traces to a collector that isn't there, and the backups replicate to a
bucket that isn't there.

## Usage

```sh
bonded check -f ./manifests                     # exit 2 if any path leaves a boundary
bonded check -f ./manifests -o json             # every finding, path and blocked flow
bonded check -f ./manifests -f ./terraform      # with the Terraform for Snowflake
bonded check --live --context prod              # the cluster as it is
bonded controller                               # status and admission, in the cluster
```

Exit codes: 0 inside every boundary, 2 any path leaves one or can't be
placed, 1 error.

## Install

Each [release](https://github.com/leeclarkuk/Bonded/releases) has `bonded`
for Linux, macOS and Windows, with checksums, and an image for the
controller, `ghcr.io/leeclarkuk/bonded:VERSION` (the version without its
`v`, such as `0.1.0`). To run a release in a cluster, set that image in
[deploy/bonded.yaml](deploy/bonded.yaml), which uses a local build. Or
build from source:

```sh
go install github.com/leeclarkuk/Bonded/cmd/bonded@latest
```

## Build

```sh
make build test lint
make demo            # exits 2: rag-leaky leaves the UK, rag-london doesn't
make kind-validate   # dry-runs the test manifests and the demo against real CRDs on kind
                     # (in a cluster without Bonded's webhook, which refuses rag-leaky)
make tf-validate     # checks the Snowflake Terraform against the provider's schema
make gif             # redraws docs/demo.gif from a real run of the demo
```

Releases are made by pushing a tag: see [docs/releasing.md](docs/releasing.md).

## Roadmap

1. A GitHub Action for pull requests.
2. Gravitee gateway config, alongside Envoy AI Gateway and LiteLLM.
3. More of the Terraform: modules, S3 replication and RDS replicas
   written in Terraform rather than Crossplane.
4. AdminNetworkPolicy, so cluster-wide policy can remove a flow too.

## Licence

[Apache 2.0](LICENSE)
