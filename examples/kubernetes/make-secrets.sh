#!/bin/sh
# Prints the Secrets that values.yaml and postgres.yaml name, with new random
# keys. Apply them once: with another database key, kigumi is locked out of
# its database.
#
#   ./make-secrets.sh | kubectl -n kigumi create -f -
set -eu
umask 077
random() { openssl rand -hex 32 | tr -d '\n'; }
b64() { base64 | tr -d '\n'; }
ec() { openssl "$@" -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes; }
work=$(mktemp -d)
trap 'rm -r "${work:?}"' EXIT
cd "$work"
ec req -x509 -days 3650 -subj "/CN=kigumi example CA" -keyout ca-key -out ca 2>/dev/null
ec req -x509 -days 3650 -subj "/CN=postgres" -addext "subjectAltName=DNS:postgres" \
	-addext "basicConstraints=critical,CA:FALSE" -CA ca -CAkey ca-key -keyout tls-key -out tls-cert 2>/dev/null
openssl genpkey -algorithm ed25519 -out audit-key 2>/dev/null
admin=$(random)
cat <<YAML
apiVersion: v1
kind: Secret
metadata: {name: kigumi}
stringData:
  database-key: "$(random)"
  database-admin-url: "postgres://kigumi_admin:$admin@postgres:5432/kigumi"
data:
  audit-key: $(b64 < audit-key)
---
apiVersion: v1
kind: Secret
metadata: {name: postgres-ca}
data:
  ca.pem: $(b64 < ca)
---
apiVersion: v1
kind: Secret
metadata: {name: postgres}
stringData:
  password: "$(random)"
  admin-password: "$admin"
data:
  tls-key: $(b64 < tls-key)
  tls-cert: $(b64 < tls-cert)
---
apiVersion: v1
kind: Secret
metadata: {name: kigumi-plugin-tokens}
stringData:
  notifications: "$(random)"
  api-docs: "$(random)"
YAML
