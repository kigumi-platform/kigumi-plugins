#!/bin/sh
# Starts the demo with the contract check in enforce mode, drives it as its
# users through every plugin (smoke/main.go), and fails when an answer is not
# the one expected or any plugin answer broke its contract. Stops the demo
# when done. `make smoke` in either repository runs it; it needs what
# run.sh needs and the demo's ports free.
# run.sh finds kigumi: KIGUMI, else built from ../kigumi, else on PATH.
set -eu
cd "$(dirname "$0")"

for port in 8080 8090 8091 8093 8094 8096 8097 8098 5556; do
	if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
		echo "something is listening on 127.0.0.1:$port: stop the running demo first" >&2
		exit 1
	fi
done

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

ok=true
(cd smoke && SMOKE_DEMO_PID=$demo go run .) || ok=false # only its processes are broken
# Also what the traffic cannot see: an API document core could not read or
# that breaks the rules leaves that API unchecked.
if grep -i 'contract' "$log" >&2; then
	echo "core logged the contract problems above ($log)" >&2
	ok=false
fi
$ok
