#!/bin/sh
# Builds the plugins, creates the demo users and runs kigumi with
# examples/demo/kigumi.yml. Needs the kigumi binary: on PATH, or set KIGUMI to
# its path (build it in the kigumi repo with `make build`).
#
#   alice / alicepass  member of admins: sees everything, including /permissions
#   bob   / bobpass1   member of dev: no /permissions, no restricted components
set -eu
cd "$(dirname "$0")"
kigumi=${KIGUMI:-kigumi}
command -v "$kigumi" >/dev/null || { echo "kigumi not found: put it on PATH or set KIGUMI=/path/to/kigumi" >&2; exit 1; }

make -C ../.. build >/dev/null

bin=../../auth-basic/bin/auth-basic
dir=data/auth-basic
add() {
	if ! "$bin" users list --data-dir "$dir" 2>/dev/null | grep -q "^$1\b"; then
		printf '%s\n%s\n' "$2" "$2" | "$bin" users add "$1" --data-dir "$dir"
	fi
}
add alice alicepass
add bob bobpass1

"$kigumi" validate -c kigumi.yml
echo "open http://127.0.0.1:8080 (alice/alicepass or bob/bobpass1)"
exec "$kigumi" run -c kigumi.yml
