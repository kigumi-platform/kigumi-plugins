#!/bin/sh
# Builds the plugins, creates the demo users and the git repository that
# catalog-source-git follows, and runs kigumi with examples/demo/kigumi.yml.
# Needs git and the kigumi binary: on PATH, or set KIGUMI to its path (build it
# in the kigumi repo with `make build`).
#
#   alice / alicepass  member of admins: sees everything, including /permissions
#   bob   / bobpass1   member of dev: no /permissions, no restricted components
set -eu
cd "$(dirname "$0")"
kigumi=${KIGUMI:-kigumi}
command -v "$kigumi" >/dev/null || { echo "kigumi not found: put it on PATH or set KIGUMI=/path/to/kigumi" >&2; exit 1; }
command -v git >/dev/null || { echo "git not found: catalog-source-git needs it" >&2; exit 1; }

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
echo "open http://127.0.0.1:8080 (alice/alicepass or bob/bobpass1)"
exec "$kigumi" run -c kigumi.yml
