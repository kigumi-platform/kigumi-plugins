#!/bin/sh
# Builds the plugins and Dex, creates the demo users and the git repository
# that catalog-source-git follows, starts Dex (the demo's OpenID Connect
# provider) and runs kigumi with examples/demo/kigumi.yml. Needs Go, git and
# the kigumi binary: on PATH, or set KIGUMI to its path (build it in the kigumi
# repo with `make build`).
#
# Three ways in, from the sign-in page at http://127.0.0.1:8080:
#   Sign in with Dex (auth-oidc)       carol@example.com / carolpass   group dev
#   Username and password (auth-basic) alice / alicepass               group admins: everything, including /permissions
#                                      bob   / bobpass1                group dev: no /permissions, no restricted components
#   Continue as guest (auth-guest)     no password                     catalog software only
set -eu
cd "$(dirname "$0")"
kigumi=${KIGUMI:-kigumi}
command -v "$kigumi" >/dev/null || { echo "kigumi not found: put it on PATH or set KIGUMI=/path/to/kigumi" >&2; exit 1; }
command -v git >/dev/null || { echo "git not found: catalog-source-git needs it" >&2; exit 1; }
command -v go >/dev/null || { echo "go not found: the plugins and Dex are built from source" >&2; exit 1; }

make -C ../.. build >/dev/null

# Dex, pinned in tools/go.mod. Rebuilt only when missing or when tools/go.sum
# changed since the last build (a copy is kept next to the binary).
mkdir -p data/bin
if [ ! -x data/bin/dex ] || ! cmp -s tools/go.sum data/bin/dex.go.sum; then
	echo "building Dex (first run takes a while)"
	(cd tools && CGO_ENABLED=0 go build -o ../data/bin/dex github.com/dexidp/dex/cmd/dex)
	cp tools/go.sum data/bin/dex.go.sum
fi

# The OIDC client secret. Demo only: it is the fixed value in dex.yml, which
# Dex needs inline; kigumi.yml reads it from this file (clientSecretFile),
# as a real deployment would.
(umask 077 && printf '%s\n' kigumi-demo-client-secret > data/oidc-client-secret)

bin=../../auth-basic/bin/auth-basic
dir=data/auth-basic
add() {
	if ! "$bin" users list --data-dir "$dir" 2>/dev/null | grep -q "^$1\b"; then
		printf '%s\n%s\n' "$2" "$2" | "$bin" users add "$1" --data-dir "$dir"
	fi
}
add alice alicepass
add bob bobpass1

# The git catalog: data/git-catalog is a repository whose main branch holds
# the files of git-catalog/. Run again after editing git-catalog/ to commit
# the change; the plugin fetches it within its interval.
repo=data/git-catalog
mkdir -p "$repo"
[ -d "$repo/.git" ] || git -C "$repo" init --quiet --initial-branch=main
find "$repo" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
cp -R git-catalog/. "$repo"/
git -C "$repo" add -A
if ! git -C "$repo" rev-parse --quiet --verify HEAD >/dev/null || ! git -C "$repo" diff --cached --quiet; then
	git -C "$repo" -c user.name=demo -c user.email=demo@localhost -c commit.gpgsign=false \
		commit --quiet -m "Update the demo git catalog"
fi
CATALOG_GIT_URL="file://$(pwd)/$repo"
export CATALOG_GIT_URL

"$kigumi" validate -c kigumi.yml

# Dex and kigumi run in the background so this shell can stop both: on exit,
# Ctrl-C or SIGTERM it stops kigumi, waits for it, then stops Dex.
dex_pid= kigumi_pid=
stop() {
	trap - EXIT INT TERM
	set +e # the processes may have exited already
	[ -n "$kigumi_pid" ] && kill "$kigumi_pid" 2>/dev/null && wait "$kigumi_pid" 2>/dev/null
	[ -n "$dex_pid" ] && kill "$dex_pid" 2>/dev/null && wait "$dex_pid" 2>/dev/null
}
trap stop EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

data/bin/dex serve dex.yml >data/dex.log 2>&1 &
dex_pid=$!
discovery=http://127.0.0.1:5556/dex/.well-known/openid-configuration
ready() {
	if command -v curl >/dev/null; then
		curl -fsS -o /dev/null "$discovery" 2>/dev/null
	elif command -v wget >/dev/null; then
		wget -q -O /dev/null "$discovery" 2>/dev/null
	else
		sleep 2 # no HTTP client to ask; Dex starts in well under that
	fi
}
tries=0
until ready; do
	tries=$((tries + 1))
	if ! kill -0 "$dex_pid" 2>/dev/null || [ "$tries" -ge 100 ]; then
		echo "Dex did not start (is port 5556 in use?); data/dex.log:" >&2
		cat data/dex.log >&2
		exit 1
	fi
	sleep 0.1
done
# Something else answering on 5556 while our Dex failed to bind.
kill -0 "$dex_pid" 2>/dev/null || { echo "Dex exited; data/dex.log:" >&2; cat data/dex.log >&2; exit 1; }

echo "open http://127.0.0.1:8080 (Dex: carol@example.com/carolpass; password: alice/alicepass or bob/bobpass1; or continue as guest)"
"$kigumi" run -c kigumi.yml &
kigumi_pid=$!
wait "$kigumi_pid"
