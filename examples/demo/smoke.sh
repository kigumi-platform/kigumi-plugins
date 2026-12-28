#!/bin/sh
# Starts the demo with the contract check in enforce mode, drives it as its
# users through every plugin (smoke/main.go), and fails when an answer is not
# the one expected or any plugin answer broke its contract. Stops the demo
# when done. `make smoke` in either repository runs it; it needs what
# run.sh needs and the demo's ports free.
# With the argument postgres (make smoke-postgres), plugins keep their
# records in a PostgreSQL it starts in a container (podman, else docker) and
# removes. What the demo has in SQLite is copied to it, and back at the end.
# run.sh finds kigumi: KIGUMI, else built from ../kigumi, else on PATH.
set -eu
cd "$(dirname "$0")"

for port in 8080 8090 8091 8093 8094 8096 8097 8098 5556; do
	if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
		echo "something is listening on 127.0.0.1:$port: stop the running demo first" >&2
		exit 1
	fi
done

pg= pgname=kigumi-smoke-postgres
if [ "${1:-}" = postgres ]; then
	for pg in podman docker none; do
		command -v "$pg" >/dev/null 2>&1 && break
	done
	[ "$pg" != none ] || { echo "smoke-postgres needs podman or docker" >&2; exit 1; }
	"$pg" rm -f "$pgname" >/dev/null 2>&1 || true
	image=docker.io/library/postgres:17-alpine
	# A registry that fails for a moment is no failure of the demo.
	for wait in 5 15 30 60 0; do
		if "$pg" image inspect "$image" >/dev/null 2>&1 || "$pg" pull -q "$image" >/dev/null; then break; fi
		[ "$wait" != 0 ] || { echo "could not download $image" >&2; exit 1; }
		sleep "$wait"
	done
	# In memory, and gone with the container.
	"$pg" run -d --rm --name "$pgname" -p 127.0.0.1::5432 --tmpfs /var/lib/postgresql/data \
		-e POSTGRES_PASSWORD=demo "$image" >/dev/null
	trap '"$pg" rm -f "$pgname" >/dev/null 2>&1' EXIT
	tries=0
	# Over TCP: while it is set up, it answers on its socket only.
	until "$pg" exec "$pgname" pg_isready -q -h 127.0.0.1 -U postgres; do
		tries=$((tries + 1))
		[ "$tries" -lt 150 ] || { echo "PostgreSQL did not start" >&2; exit 1; }
		sleep 0.2
	done
	DEMO_POSTGRES_URL="postgres://postgres:demo@$("$pg" port "$pgname" 5432/tcp | head -n 1)/postgres"
	export DEMO_POSTGRES_URL
fi

mkdir -p data
log=data/smoke.log
# A copy, for the test to change and reload; beside it, for its paths.
cp kigumi.yml .kigumi.smoke.yml
DEMO_CONFIG=.kigumi.smoke.yml KIGUMI_CONTRACT_CHECK=enforce ./run.sh >"$log" 2>&1 &
demo=$!
stop() {
	status=$?
	trap - EXIT INT
	trap '' TERM # stopping the demo can signal this process group too
	kill "$demo" 2>/dev/null && wait "$demo" 2>/dev/null || true # run.sh answers TERM with 143
	rm -f .kigumi.smoke.yml
	# Back to where the next run looks for them: core has told the audit
	# plugin of events that are only in the container.
	if [ -n "$pg" ] && [ -s data/database-copied ]; then
		rm -f data/database-copied
		(. data/postgres.env && CATALOG_GIT_URL=unused KIGUMI_CONTRACT_CHECK=warn data/bin/kigumi db copy --to sqlite --replace -c kigumi.yml) >>"$log" 2>&1 ||
			{ echo "smoke: the records were not copied back to SQLite; $log says why" >&2; status=1; }
	fi
	[ -z "$pg" ] || "$pg" rm -f "$pgname" >/dev/null 2>&1 || true
	exit "$status"
}
trap stop EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The first run builds the plugins and Dex and downloads Dagu.
tries=0
# ok, not only 200: core takes traffic while plugins are still starting.
until curl -fsS "http://127.0.0.1:8080/_kigumi/health" 2>/dev/null | grep -q '"ok"'; do
	tries=$((tries + 1))
	if ! kill -0 "$demo" 2>/dev/null || [ "$tries" -ge 3000 ]; then # 10 minutes
		echo "the demo did not start; $log:" >&2
		cat "$log" >&2
		exit 1
	fi
	sleep 0.2
done

[ ! -f data/postgres.env ] || . data/postgres.env # for the kigumi commands the test runs
ok=true
(cd smoke && SMOKE_DEMO_PID=$demo go run .) || ok=false # only its processes are broken
# Also what the traffic cannot see: an API document core could not read or
# that breaks the rules leaves that API unchecked.
if grep -i 'contract' "$log" >&2; then
	echo "core logged the contract problems above ($log)" >&2
	ok=false
fi
# And a healthy start that looks broken: a plugin core refuses while it starts,
# or one that takes the empty config it starts with for its own.
if grep -e 'plugin token required' -e 'ignoring invalid KIGUMI_CONFIG' "$log" >&2; then
	echo "plugins logged the errors above while they started ($log)" >&2
	ok=false
fi
$ok
