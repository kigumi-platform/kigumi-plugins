#!/bin/sh
# Starts the demo with the contract check in enforce mode, drives it as its
# users through every plugin (smoke/main.go), and fails when an answer is not
# the one expected or any plugin answer broke its contract. Stops the demo
# when done. `make smoke` in the repository root runs it; it needs what
# run.sh needs and the demo's ports free.
#
# kigumi is built from the core repository next to this one (../kigumi, where
# the plugins' go.mod files already find kigumi/spec), so the smoke test
# always runs the core you have checked out. Set KIGUMI to use another binary.
set -eu
cd "$(dirname "$0")"

if [ -z "${KIGUMI:-}" ]; then
	core=../../../kigumi
	[ -f "$core/Makefile" ] || { echo "kigumi core not found at $(cd ../../.. && pwd)/kigumi: check it out there or set KIGUMI" >&2; exit 1; }
	make -C "$core" build >/dev/null
	KIGUMI=$(cd "$core" && pwd)/bin/kigumi
fi
export KIGUMI

for port in 8080 8090 5556; do
	if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
		echo "something is listening on 127.0.0.1:$port: stop the running demo first" >&2
		exit 1
	fi
done

mkdir -p data
log=data/smoke.log
KIGUMI_CONTRACT_CHECK=enforce ./run.sh >"$log" 2>&1 &
demo=$!
stop() {
	status=$?
	trap - EXIT INT
	trap '' TERM # stopping the demo can signal this process group too
	kill "$demo" 2>/dev/null && wait "$demo" 2>/dev/null || true # run.sh answers TERM with 143
	exit "$status"
}
trap stop EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The first run builds the plugins and Dex and downloads Dagu.
tries=0
until curl -fsS -o /dev/null "http://127.0.0.1:8080/_kigumi/health" 2>/dev/null; do
	tries=$((tries + 1))
	if ! kill -0 "$demo" 2>/dev/null || [ "$tries" -ge 600 ]; then
		echo "the demo did not start; $log:" >&2
		cat "$log" >&2
		exit 1
	fi
	sleep 1
done

ok=true
(cd smoke && go run .) || ok=false
# Also what the traffic cannot see: an API document core could not read or
# that breaks the rules leaves that API unchecked.
if grep -i 'contract' "$log" >&2; then
	echo "core logged the contract problems above ($log)" >&2
	ok=false
fi
$ok
