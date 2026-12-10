# Bonded

A DataBoundary names the regions an AI stack's data may live in. Bonded
follows every path a prompt, an embedding or a document can take out of the
stack, from the manifests alone, and fails if any of them ends outside
those regions.

Gateways enforce residency on the model call. The other paths are easier to
miss: a trace exporter that ships prompts to a US endpoint, a backup bucket
that replicates to another region, a mirror that copies a topic to another
cluster. Bonded reads those from the same manifests the stack is deployed
from, so the answer to "where does our data go?" comes from the config, not
from a contract.

Bonded is early. It follows storage, replication and Kafka today.
Telemetry exporters, model endpoints, egress policy and Snowflake are being
added one at a time.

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

Snowflake account URLs (`<account>.eu-west-2.aws.snowflakecomputing.com`)
are placed by the region in them. An org-account URL has no region, so it
is Unresolved until `spec.endpoints` places it.

`make kind-validate` dry-runs the test manifests against provider-aws
v2.10.0's and Strimzi 1.3.1's CRDs on a kind cluster, with strict field
validation, so the field names Bonded reads are real.

## What a result means

- **Egress**: data reaches somewhere outside the boundary. The report gives
  the classes of data (prompts, embeddings, documents, telemetry) and the
  full path.
- **Unresolved**: Bonded can't place a host, bucket or cluster, so the check
  fails rather than guesses. Place it with `spec.endpoints`.
- **Excepted**: an Egress that an exception accepts. It is reported with its
  reason and doesn't fail the check.

Bonded places a host from the boundary's endpoints first, then Kubernetes
service names, then the region in an AWS or Google Cloud endpoint, then a
table of SaaS endpoints. It never looks anything up on the network. A
workload is assumed to hold every class of data, and each flow says what it
carries, so a result is an upper bound.

Some things are not followed yet. A bucket name that is built at runtime,
rather than written in the manifests, is missed. Aurora clusters, global
databases and snapshot copies are not read. MirrorMaker 2's topic patterns
are Java regexes, which Bonded reads as Go regexes: the common ones mean
the same, and a pattern Go can't read is reported as written. A mirror is
followed even when its pattern matches no `KafkaTopic` in the manifests,
because topics can be created without one. Crossplane composites are read
only as the managed resources they render, so render them first.

## Usage

```
make build
./bin/bonded check -f ./manifests            # exit 2 if any path leaves a boundary
./bin/bonded check -f ./manifests -o json
```

Exit codes: 0 inside every boundary, 2 any path leaves one or can't be
placed, 1 error.
