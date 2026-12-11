#!/usr/bin/env bash
# Creates a throwaway CA and serving certificate for Bonded's webhook,
# stores them in the bonded-webhook-tls secret, and sets the webhooks'
# caBundle. For local clusters; use cert-manager elsewhere.
set -euo pipefail
ctx=${1:?usage: webhook-certs.sh <kube-context>}
svc=bonded.bonded-system.svc
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
cat > "$dir/ext.cnf" <<CNF
[req]
distinguished_name = dn
[dn]
[ext]
subjectAltName = DNS:$svc,DNS:$svc.cluster.local
extendedKeyUsage = serverAuth
CNF
openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=bonded-ca" \
  -keyout "$dir/ca.key" -out "$dir/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=$svc" -config "$dir/ext.cnf" \
  -keyout "$dir/tls.key" -out "$dir/tls.csr" 2>/dev/null
openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial \
  -days 30 -extfile "$dir/ext.cnf" -extensions ext -out "$dir/tls.crt" 2>/dev/null
kubectl --context "$ctx" -n bonded-system create secret tls bonded-webhook-tls \
  --cert "$dir/tls.crt" --key "$dir/tls.key" --dry-run=client -o yaml | kubectl --context "$ctx" apply -f -
ca=$(base64 < "$dir/ca.crt" | tr -d '\n')
kubectl --context "$ctx" patch validatingwebhookconfiguration bonded --type=json \
  -p "[{\"op\":\"add\",\"path\":\"/webhooks/0/clientConfig/caBundle\",\"value\":\"$ca\"},{\"op\":\"add\",\"path\":\"/webhooks/1/clientConfig/caBundle\",\"value\":\"$ca\"}]"
