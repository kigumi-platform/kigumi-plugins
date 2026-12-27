#!/bin/sh
# Makes the secrets compose.yaml mounts, once. Every replica gets the same
# ones. The folder is yours alone; each file is readable by others so the
# containers' user can read what is mounted into them.
set -eu
cd "$(dirname "$0")"
umask 077
mkdir -p secrets webhook-secrets
chmod 700 secrets
chmod 755 webhook-secrets
random() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
made() { chmod 644 "secrets/$1"; echo "made secrets/$1"; }
for name in database-key notifications-token notify-webhook-token postgres-password kigumi-admin-password; do
	[ -s "secrets/$name" ] || { random > "secrets/$name"; made "$name"; }
done
[ -s secrets/database-admin-url ] || {
	printf 'postgres://kigumi_admin:%s@postgres:5432/kigumi\n' "$(cat secrets/kigumi-admin-password)" > secrets/database-admin-url
	made database-admin-url
}
[ -s secrets/audit-key ] || { openssl genpkey -algorithm ed25519 -out secrets/audit-key 2>/dev/null; made audit-key; }
# PostgreSQL's certificate, from a CA of its own.
[ -s secrets/postgres-ca ] || {
	ca=$(mktemp)
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 -subj "/CN=kigumi example CA" \
		-keyout "$ca" -out secrets/postgres-ca 2>/dev/null
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 3650 -subj "/CN=postgres" \
		-addext "subjectAltName=DNS:postgres" -addext "basicConstraints=critical,CA:FALSE" \
		-CA secrets/postgres-ca -CAkey "$ca" -keyout secrets/postgres-tls-key -out secrets/postgres-tls-cert 2>/dev/null
	rm -f "$ca"
	for name in postgres-ca postgres-tls-cert postgres-tls-key; do made "$name"; done
}
