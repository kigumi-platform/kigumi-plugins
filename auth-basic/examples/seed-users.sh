#!/bin/sh
# Creates two example users in data/auth-basic next to this script (the data
# directory examples/kigumi.yml gives auth-basic). Example passwords only.
set -eu
cd "$(dirname "$0")"
bin=../bin/auth-basic
dir=data/auth-basic
add() {
	if "$bin" users list --data-dir "$dir" 2>/dev/null | grep -q "^$1\b"; then
		echo "$1 exists"
	else
		printf '%s\n%s\n' "$2" "$2" | "$bin" users add "$1" --groups "$3" --data-dir "$dir"
	fi
}
add alice alicepass admins
add bob bobpass1 dev
"$bin" users list --data-dir "$dir"
