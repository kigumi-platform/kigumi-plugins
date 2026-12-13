#!/bin/sh
# Makes the tokens compose.yaml mounts as secrets, once. The folder is
# yours alone; each file is readable by others so the containers' user can
# read the copy mounted into them, which only reaches them through this
# folder.
set -eu
cd "$(dirname "$0")"
umask 077
mkdir -p secrets
chmod 700 secrets
for name in api-docs-token; do
	f="secrets/$name"
	[ -s "$f" ] && continue
	head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$f"
	chmod 644 "$f"
	echo "made $f"
done
