#!/bin/sh
# Runs compose.yaml from the images built here and checks it works as
# README.md says: every plugin ready, managed and external, each container's
# health check passing, an admin added and signed in, and the external
# plugin's page served through core. Leaves nothing behind. make
# compose-smoke runs it after make bundle and make image PLUGIN=api-docs.
#
# COMPOSE is the compose command (default: docker compose with docker
# buildx, else podman compose); KIGUMI_PORT a free port (default 18080).
set -eu
cd "$(dirname "$0")"
port=${KIGUMI_PORT:-18080}
base=http://127.0.0.1:$port
if [ -z "${COMPOSE:-}" ]; then
	if docker buildx version >/dev/null 2>&1; then COMPOSE="docker compose"; ENGINE=docker
	else COMPOSE="podman compose"; ENGINE=podman; fi
fi
ENGINE=${ENGINE:-${COMPOSE%% *}}
project=kigumi-smoke-$$
jar=$(mktemp)
fail() { echo "compose-smoke: $*" >&2; $COMPOSE -p $project logs --no-color 2>&1 | tail -40 >&2; exit 1; }
cleanup() { rm -f "$jar"; KIGUMI_PORT=$port $COMPOSE -p $project down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT INT TERM

./make-secrets.sh >/dev/null
KIGUMI_PORT=$port $COMPOSE -p $project up -d >/dev/null 2>&1 || fail "up failed"
kigumi=$($ENGINE ps -q --filter label=com.docker.compose.project=$project --filter label=com.docker.compose.service=kigumi)
apidocs=$($ENGINE ps -q --filter label=com.docker.compose.project=$project --filter label=com.docker.compose.service=api-docs)
[ -n "$kigumi" ] && [ -n "$apidocs" ] || fail "containers not found"

# Ready: core answers 200 only when every plugin, external ones too, is.
i=0; until curl -sf -o /dev/null $base/_kigumi/health; do
	i=$((i+1)); [ $i -lt 60 ] || fail "not ready after 120s: $(curl -s $base/_kigumi/health)"; sleep 2; done

# The images' own health checks, run now rather than waiting for the
# engine's schedule.
for c in $kigumi $apidocs; do $ENGINE healthcheck run $c >/dev/null 2>&1 || fail "health check failed in $c"; done

# The admin, as README.md adds them.
printf 'smoke-pass-1\nsmoke-pass-1\n' | $ENGINE exec -i $kigumi /usr/lib/kigumi/plugins/auth-basic/auth-basic \
	users add admin --groups admins --data-dir /data/auth-basic >/dev/null || fail "users add failed"

# Signing in as a browser does.
loc=$(curl -s -c $jar -b $jar -o /dev/null -w '%{redirect_url}' "$base/_kigumi/login?provider=auth-basic&next=/home/")
id=$(printf '%s' "$loc" | sed -n 's/.*login=\([^&]*\).*/\1/p')
[ -n "$id" ] || fail "no sign-in started: $loc"
curl -s -c $jar -b $jar -o /dev/null "$loc"
complete=$(curl -s -c $jar -b $jar -o /dev/null -w '%{redirect_url}' -X POST \
	--data-urlencode username=admin --data-urlencode password=smoke-pass-1 --data-urlencode login=$id $base/auth/login)
case $complete in *"/_kigumi/login/complete?"*) ;; *) fail "sign-in form answered: $complete";; esac
curl -s -c $jar -b $jar -o /dev/null "$complete"
curl -s -b $jar $base/_kigumi/me | grep -q '"sub":"user:default/admin"' || fail "not signed in as admin"
[ "$(curl -s -b $jar -o /dev/null -w '%{http_code}' $base/api-docs/)" = 200 ] || fail "external plugin's page not served"

# Hardened as the README says: non-root, read-only.
[ "$($ENGINE inspect -f '{{.Config.User}}' $kigumi)" = 65532:65532 ] || fail "core not running as 65532"
[ "$($ENGINE inspect -f '{{.HostConfig.ReadonlyRootfs}}' $apidocs)" = true ] || fail "plugin root filesystem writable"

echo "compose-smoke: ok"
