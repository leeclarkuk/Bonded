#!/usr/bin/env bash
# Checks Bonded running in a cluster: run after `make deploy`. Applies the
# demo with kubectl, then checks that rag-london is admitted and inside
# its boundary, and that each of rag-leaky's three paths out is refused.
set -euo pipefail
ctx=${1:?usage: e2e.sh <kube-context>}
k() { kubectl --context "$ctx" "$@"; }
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

# The rollout can finish before the Service routes to the new pod: wait
# until the webhook answers a dry run.
for i in $(seq 30); do
  k apply --dry-run=server -f examples/demo/platform/ > /dev/null 2>&1 && break
  test "$i" = 30 && { echo "Bonded's webhook doesn't answer"; exit 1; }
  sleep 2
done

k apply -f examples/demo/platform/
k apply -f examples/demo/rag-london/00-boundary.yaml -f examples/demo/rag-leaky/00-boundary.yaml

k apply -f examples/demo/rag-london/
k -n rag-london wait databoundary/uk-only --for=jsonpath='{.status.conditions[0].status}'=True --timeout=120s

# kubectl applies the rest of rag-leaky and exits non-zero for what is
# refused.
if k apply -f examples/demo/rag-leaky/ 2> "$dir/leaky.err"; then
  echo "rag-leaky was admitted whole"
  exit 1
fi
cat "$dir/leaky.err"
for path in api.honeycomb.io Bucket/leaky-vectors-dr Cluster/msk-dublin; do
  grep -q "would send data out of its boundary: .*$path" "$dir/leaky.err" || { echo "no refusal for $path"; exit 1; }
done
if grep -qv 'would send data out of its boundary' "$dir/leaky.err"; then
  echo "rag-leaky failed for another reason"
  exit 1
fi

# What was admitted points at what wasn't, so the boundary isn't inside.
k -n rag-leaky wait databoundary/uk-only --for=jsonpath='{.status.conditions[0].status}'=False --timeout=120s
k get databoundaries -n rag-london
k get databoundaries -n rag-leaky

# A boundary with an unknown region is refused for what it says.
if k apply -f - <<'EOF' 2> "$dir/bad.err"
apiVersion: bonded.dev/v1alpha1
kind: DataBoundary
metadata: {name: narnia, namespace: rag-london}
spec:
  regions: [Narnia]
  cluster: {region: aws/eu-west-2}
EOF
then
  echo "a boundary with an unknown region was admitted"
  exit 1
fi
grep -q 'spec.regions' "$dir/bad.err"
echo "e2e: ok"
