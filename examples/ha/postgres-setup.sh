#!/bin/sh
# Runs once, in the new PostgreSQL. It turns TLS on, and makes the user that makes core's and the
# plugins' schemas and logins (database.adminUrlFile in kigumi.yml).
set -eu
cp /run/secrets/postgres-tls-cert "$PGDATA/server.crt"
cp /run/secrets/postgres-tls-key "$PGDATA/server.key"
chmod 600 "$PGDATA/server.key"
echo "ssl = on" >> "$PGDATA/postgresql.conf"
sed -i 's/^host all all all /hostssl all all all /' "$PGDATA/pg_hba.conf" # nobody signs in unencrypted
psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -v password="$(cat /run/secrets/kigumi-admin-password)" <<-'SQL'
	CREATE ROLE kigumi_admin LOGIN CREATEROLE PASSWORD :'password';
	GRANT CREATE ON DATABASE kigumi TO kigumi_admin;
SQL
