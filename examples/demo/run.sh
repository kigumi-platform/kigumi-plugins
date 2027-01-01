#!/bin/sh
# Builds the plugins and Dex, downloads Dagu, OpenBao and gomplate, creates the demo users and the
# git repositories that catalog-source-git and docs-source-git read, starts
# Dex (the demo's OpenID Connect provider), Dagu (the workflow engine whose
# runs the workflows plugin shows), OpenBao (the secret store, which
# answers as Vault does), githttp (which serves the docs repository) and
# mailsink (a stand-in mail server notify-email sends to), hooksink (a
# stand-in webhook receiver notify-webhook sends to), tracesink (a stand-in
# OpenTelemetry collector core sends its spans to), ciissuer (a stand-in CI
# platform whose job tokens auth-token exchanges), auditstore (stand-ins for
# the places the audit sinks keep core's audit log: HTTP, syslog and S3),
# forge (a stand-in git host and container registry scm and registry take
# webhooks from), and runs kigumi with examples/demo/kigumi.yml. Needs Go, git and curl, and
# kigumi: KIGUMI, else built from ../kigumi next to this repository, else
# on PATH. `make demo` in either repository runs it, and `make dev` here runs
# it with kigumi dev, for changing plugins.
#
# Three ways in, from the sign-in page at http://127.0.0.1:8080:
#   Sign in with Dex (auth-oidc)       carol@example.com / carolpass   group dev
#   Username and password (auth-basic) alice / alicepass               group admins: everything, including /permissions
#                                      bob   / bobpass1                group dev: no /permissions, no restricted components
#   Continue as guest (auth-guest)     no password                     kigumi's own docs and APIs
# Dagu, at http://127.0.0.1:8090:       admin / adminpass
# OpenBao, at http://127.0.0.1:8098:    token demo-root
set -eu
cd "$(dirname "$0")"
command -v git >/dev/null || { echo "git not found: catalog-source-git needs it" >&2; exit 1; }
command -v go >/dev/null || { echo "go not found: the plugins and Dex are built from source" >&2; exit 1; }
# kigumi: KIGUMI when set, else built from the core repository next to this
# one (../kigumi, where the plugins' go.mod files find kigumi/spec), so the
# demo runs the core checked out there; else the one on PATH.
core=../../../kigumi
if [ -n "${KIGUMI:-}" ]; then
	kigumi=$KIGUMI
elif [ -f "$core/Makefile" ]; then
	make -C "$core" build >/dev/null
	kigumi=$(cd "$core" && pwd)/bin/kigumi
else
	kigumi=kigumi
fi
command -v "$kigumi" >/dev/null || { echo "kigumi not found: check it out next to this repository, put it on PATH or set KIGUMI=/path/to/kigumi" >&2; exit 1; }
command -v curl >/dev/null || { echo "curl not found: run.sh downloads Dagu, OpenBao and gomplate and sets Dagu up through its API" >&2; exit 1; }

make -C ../.. -j"$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)" build >/dev/null # each plugin at once

# Dex, pinned in tools/go.mod. Rebuilt only when missing or when tools/go.sum
# changed since the last build (a copy is kept next to the binary).
mkdir -p data/bin data/policies data/logs
# kigumi too, for workflow steps: create-service checks what it renders.
ln -sf "$(command -v "$kigumi")" data/bin/kigumi
if [ ! -x data/bin/dex ] || ! cmp -s tools/go.sum data/bin/dex.go.sum; then
	echo "building Dex (first run takes a while)"
	(cd tools && CGO_ENABLED=0 go build -o ../data/bin/dex github.com/dexidp/dex/cmd/dex)
	cp tools/go.sum data/bin/dex.go.sum
fi
# Dagu, downloaded: its web UI is built with Node and only its release
# binaries have it, so it is not built from source like Dex. The version is
# pinned and each download checked against the release's SHA-256 sums.
dagu_version=2.25.8
if [ ! -x data/bin/dagu ] || [ "$(cat data/bin/dagu.version 2>/dev/null)" != "$dagu_version" ]; then
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64) dagu_platform=linux_amd64 dagu_sum=f5ab106c186c698fb203191c0b041e3fac9e1e491bf2e5047e521fada7dc4593 ;;
	Linux-aarch64 | Linux-arm64) dagu_platform=linux_arm64 dagu_sum=57d5ad10704cad69badaee9a65377b2dd4035bde11136d32977b208fcbba04e4 ;;
	Darwin-x86_64) dagu_platform=darwin_amd64 dagu_sum=2c082e89fffe4beb07c32667ef8a42d080f0f9a9724bc65caca2872be6910c2f ;;
	Darwin-arm64) dagu_platform=darwin_arm64 dagu_sum=77668a6a9418d438dd137751e47a6f96e363d09912905fa3144d5077a708be7a ;;
	*) echo "no Dagu release pinned for $(uname -s) $(uname -m)" >&2; exit 1 ;;
	esac
	echo "downloading Dagu $dagu_version"
	tmp=$(mktemp -d)
	curl -fsSL --retry 5 -o "$tmp/dagu.tar.gz" \
		"https://github.com/dagucloud/dagu/releases/download/v$dagu_version/dagu_${dagu_version}_$dagu_platform.tar.gz"
	if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/dagu.tar.gz"); else got=$(shasum -a 256 "$tmp/dagu.tar.gz"); fi
	[ "${got%% *}" = "$dagu_sum" ] || { echo "the Dagu download does not match its pinned SHA-256" >&2; rm -rf "$tmp"; exit 1; }
	tar -xzf "$tmp/dagu.tar.gz" -C "$tmp" dagu
	mv "$tmp/dagu" data/bin/dagu
	rm -rf "$tmp"
	echo "$dagu_version" > data/bin/dagu.version
fi
# OpenBao, downloaded: the open source fork of Vault, with the same API, as
# the demo's secret store.
openbao_version=2.7.4
if [ ! -x data/bin/bao ] || [ "$(cat data/bin/bao.version 2>/dev/null)" != "$openbao_version" ]; then
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64) openbao_platform=linux_amd64 openbao_sum=07da74902ea02b35acf06dd5e446e02fd8dd982f82ca06a0ae6c4e27a38d0cd4 ;;
	Linux-aarch64 | Linux-arm64) openbao_platform=linux_arm64 openbao_sum=983ce6e4c9bc431d2f8767f72286bb4989859c3526ecc30c529d2c36a7c098b8 ;;
	Darwin-x86_64) openbao_platform=darwin_amd64 openbao_sum=e2a123f91a24b9c068ad5709c3fc5f81b716190a7129b7ec3497a55fc746115e ;;
	Darwin-arm64) openbao_platform=darwin_arm64 openbao_sum=b6eeaff4e61f884b497ce7eaf5324e9689747b93f5138dac9f53fdc915859791 ;;
	*) echo "no OpenBao release pinned for $(uname -s) $(uname -m)" >&2; exit 1 ;;
	esac
	echo "downloading OpenBao $openbao_version"
	tmp=$(mktemp -d)
	curl -fsSL --retry 5 -o "$tmp/openbao.tar.gz" \
		"https://github.com/openbao/openbao/releases/download/v$openbao_version/openbao_${openbao_version}_$openbao_platform.tar.gz"
	if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/openbao.tar.gz"); else got=$(shasum -a 256 "$tmp/openbao.tar.gz"); fi
	[ "${got%% *}" = "$openbao_sum" ] || { echo "the OpenBao download does not match its pinned SHA-256" >&2; rm -rf "$tmp"; exit 1; }
	tar -xzf "$tmp/openbao.tar.gz" -C "$tmp" bao
	mv "$tmp/bao" data/bin/bao
	rm -rf "$tmp"
	echo "$openbao_version" > data/bin/bao.version
fi
# gomplate, which create-service renders templates/service with: any
# template tool would do, and this one is a single download. Pinned and
# checked like Dagu.
gomplate_version=5.3.1
if [ ! -x data/bin/gomplate ] || [ "$(cat data/bin/gomplate.version 2>/dev/null)" != "$gomplate_version" ]; then
	case "$(uname -s)-$(uname -m)" in
	Linux-x86_64) gomplate_platform=linux-amd64 gomplate_sum=2a618bfb02a54dd3c76d92ae4375ccc1f33eeb0545d6565ea7c3388359cb93f8 ;;
	Linux-aarch64 | Linux-arm64) gomplate_platform=linux-arm64 gomplate_sum=d00242bd08eda5badcea34491b392437237722e7d7e00f8ed05686124a43f61b ;;
	Darwin-x86_64) gomplate_platform=darwin-amd64 gomplate_sum=d4696f43b04a28ecdd920ad3a90889f979fdade4c437278eac081bf9cbbd52b6 ;;
	Darwin-arm64) gomplate_platform=darwin-arm64 gomplate_sum=5323cadb7db2c5b14e63e5d5196eaa0bb5d43a53d1fde7a69287f86949870720 ;;
	*) echo "no gomplate release pinned for $(uname -s) $(uname -m)" >&2; exit 1 ;;
	esac
	echo "downloading gomplate $gomplate_version"
	tmp=$(mktemp -d)
	curl -fsSL --retry 5 -o "$tmp/gomplate" \
		"https://github.com/hairyhenderson/gomplate/releases/download/v$gomplate_version/gomplate_$gomplate_platform"
	if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/gomplate"); else got=$(shasum -a 256 "$tmp/gomplate"); fi
	[ "${got%% *}" = "$gomplate_sum" ] || { echo "the gomplate download does not match its pinned SHA-256" >&2; rm -rf "$tmp"; exit 1; }
	chmod +x "$tmp/gomplate"
	mv "$tmp/gomplate" data/bin/gomplate
	rm -rf "$tmp"
	echo "$gomplate_version" > data/bin/gomplate.version
fi

# The OIDC client secret. Demo only: it is the fixed value in dex.yml, which
# Dex needs inline; kigumi.yml reads it from this file (clientSecretFile),
# as a real deployment would.
(umask 077 && printf '%s\n' kigumi-demo-client-secret > data/oidc-client-secret)

# notify-webhook's secrets, which Webhook entities name: here the signing
# secret of dev's webhooks (git-catalog/notify-routing.yaml), which hooksink
# checks. Random, made once, as Standard Webhooks writes them (whsec_<base64>).
(umask 077 && mkdir -p data/webhook-secrets/default/dev)   # a folder per owner group
[ -s data/webhook-secrets/default/dev/dev-hooks ] || (umask 077 && printf 'whsec_%s\n' "$(head -c 32 /dev/urandom | base64)" > data/webhook-secrets/default/dev/dev-hooks)
(umask 077 && mkdir -p data/event-intake-secrets/default/dev)   # IncomingWebhooks' secrets, a folder per owner group
[ -s data/event-intake-secrets/default/dev/dev-ci-hook ] || (umask 077 && head -c 24 /dev/urandom | base64 > data/event-intake-secrets/default/dev/dev-ci-hook)

# scm's and registry's secrets (kigumi.yml secretsDir), which forge (below)
# signs its webhooks with: random, made once. forge-api is the read token
# scm sends forge's API, which takes any; forge-read is what registry reads
# forge's images with, which forge's token service checks; forge-read and
# forge-hook of sonarqube and dependencytrack do the same for what it answers
# as those.
(umask 077 && mkdir -p data/scm-secrets data/registry-secrets data/sonarqube-secrets data/dependencytrack-secrets)
for f in data/scm-secrets/forge-hook data/scm-secrets/forge-api data/scm-secrets/forge-status data/registry-secrets/forge-hook data/registry-secrets/forge-read data/sonarqube-secrets/forge-hook data/sonarqube-secrets/forge-read data/dependencytrack-secrets/forge-hook data/dependencytrack-secrets/forge-read; do
	[ -s "$f" ] || (umask 077 && head -c 32 /dev/urandom | base64 | tr -d '/+=' > "$f")
done

bin=../../auth-basic/bin/auth-basic
dir=data/auth-basic
add() {
	if ! "$bin" users list --data-dir "$dir" 2>/dev/null | grep -q "^$1\b"; then
		printf '%s\n%s\n' "$2" "$2" | "$bin" users add "$1" --data-dir "$dir"
	fi
}
add alice alicepass
add bob bobpass1


# The git repositories: data/<name> is a repository whose main branch holds
# the files of <name>/. Run again after editing them to commit the change;
# the plugins fetch it within their interval. git-catalog is the catalog
# catalog-source-git follows; git-docs holds docs, served over HTTP by
# githttp (below) as a git host would, for docs-source-git.
gitrepo() {
	repo=data/$1
	mkdir -p "$repo"
	[ -d "$repo/.git" ] || git -C "$repo" init --quiet --initial-branch=main
	find "$repo" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
	cp -R "$1"/. "$repo"/
	# jp-holidays, the public holidays from last year to two years ahead.
	[ "$1" = git-catalog ] && data/bin/jpholidays -out "$repo/jp-holidays.yaml"
	git -C "$repo" add -A
	if ! git -C "$repo" rev-parse --quiet --verify HEAD >/dev/null || ! git -C "$repo" diff --cached --quiet; then
		git -C "$repo" -c user.name=demo -c user.email=demo@localhost -c commit.gpgsign=false \
			commit --quiet -m "Update the demo $1"
	fi
}
(cd tools && go build -o ../data/bin/jpholidays ./jpholidays)
gitrepo git-catalog
gitrepo git-docs
git -C data/git-docs config uploadpack.allowFilter true # docs-source-git leaves big files out
touch data/git-docs/.git/git-daemon-export-ok          # the one repository githttp serves
(cd tools && go build -o ../data/bin/githttp ./githttp && go build -o ../data/bin/mailsink ./mailsink && go build -o ../data/bin/hooksink ./hooksink && go build -o ../data/bin/tracesink ./tracesink && go build -o ../data/bin/ciissuer ./ciissuer && go build -o ../data/bin/auditstore ./auditstore && go build -o ../data/bin/forge ./forge && go build -o ../data/bin/eoldates ./eoldates && go build -o ../data/bin/scanner ./scanner)
data/bin/eoldates -out data/dates.json # until when software is supported, for end-of-life
data/bin/scanner -lists data # which made-up problems are attacked, for security
CATALOG_GIT_URL="file://$(pwd)/data/git-catalog"
export CATALOG_GIT_URL
# warn logs plugins' answers that break their contracts; make smoke sets enforce.
export KIGUMI_CONTRACT_CHECK="${KIGUMI_CONTRACT_CHECK:-warn}"
# Core, and the plugins it runs, send their spans every second, not the
# SDK's five, so a trace is in the collector by the time you look (OTel's
# batch span processor setting).
export OTEL_BSP_SCHEDULE_DELAY="${OTEL_BSP_SCHEDULE_DELAY:-1000}"

# With DEMO_POSTGRES_URL, the URL of a PostgreSQL user that may make schemas
# and logins, plugins keep their records there. The first time, what the
# demo has in SQLite is copied to it.
rm -f data/postgres.env
if [ -n "${DEMO_POSTGRES_URL:-}" ]; then
	[ -s data/database.key ] || (umask 077 && head -c 32 /dev/urandom | base64 > data/database.key)
	(umask 077 && printf '%s\n' "$DEMO_POSTGRES_URL" > data/database-admin-url)
	cat > data/postgres.env <<EOF
export KIGUMI__DATABASE__URL='$(printf '%s' "$DEMO_POSTGRES_URL" | sed 's#//[^/@]*@#//#')'
export KIGUMI__DATABASE__KEY_FILE='$(pwd)/data/database.key'
export KIGUMI__DATABASE__ADMIN_URL_FILE='$(pwd)/data/database-admin-url'
EOF
	. data/postgres.env
	"$kigumi" db setup -c kigumi.yml
	if [ "$(cat data/database-copied 2>/dev/null)" != "$DEMO_POSTGRES_URL" ]; then
		"$kigumi" db copy -c kigumi.yml
		(umask 077 && printf '%s\n' "$DEMO_POSTGRES_URL" > data/database-copied)
	fi
	"$kigumi" db check -c kigumi.yml
fi

"$kigumi" validate --strict -c kigumi.yml # every plugin checked, as in CI

# Dex and kigumi run in the background so this shell can stop both: on exit,
# Ctrl-C or SIGTERM it stops kigumi, waits for it, then stops Dex.
dex_pid= dagu_pid= githttp_pid= mailsink_pid= hooksink_pid= tracesink_pid= ciissuer_pid= auditstore_pid= forge_pid= scanner_pid= openbao_pid= kigumi_pid=
stop() {
	trap - EXIT INT TERM
	set +e # the processes may have exited already
	[ -n "$kigumi_pid" ] && kill "$kigumi_pid" 2>/dev/null && wait "$kigumi_pid" 2>/dev/null
	[ -n "$scanner_pid" ] && kill "$scanner_pid" 2>/dev/null && wait "$scanner_pid" 2>/dev/null
	[ -n "$dagu_pid" ] && kill "$dagu_pid" 2>/dev/null && wait "$dagu_pid" 2>/dev/null
	[ -n "$dex_pid" ] && kill "$dex_pid" 2>/dev/null && wait "$dex_pid" 2>/dev/null
	[ -n "$githttp_pid" ] && kill "$githttp_pid" 2>/dev/null && wait "$githttp_pid" 2>/dev/null
	[ -n "$mailsink_pid" ] && kill "$mailsink_pid" 2>/dev/null && wait "$mailsink_pid" 2>/dev/null
	[ -n "$hooksink_pid" ] && kill "$hooksink_pid" 2>/dev/null && wait "$hooksink_pid" 2>/dev/null
	[ -n "$tracesink_pid" ] && kill "$tracesink_pid" 2>/dev/null && wait "$tracesink_pid" 2>/dev/null
	[ -n "$ciissuer_pid" ] && kill "$ciissuer_pid" 2>/dev/null && wait "$ciissuer_pid" 2>/dev/null
	[ -n "$auditstore_pid" ] && kill "$auditstore_pid" 2>/dev/null && wait "$auditstore_pid" 2>/dev/null
	[ -n "$openbao_pid" ] && kill "$openbao_pid" 2>/dev/null && wait "$openbao_pid" 2>/dev/null
	[ -n "$forge_pid" ] && kill "$forge_pid" 2>/dev/null && wait "$forge_pid" 2>/dev/null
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

# OpenBao, on 127.0.0.1:8098, holds the teams' secrets
# (git-catalog/secret-stores.yaml). A dev server: in memory, so each start
# makes new values. Two tokens come out of it, each with a policy of its own:
# secret-store-vault's sees names and dates and never a value, and dev's
# reads dev's values, for its Workflows' steps (dagu/publish-receipts.yaml).
# The root token is only for you to look around with.
data/bin/bao server -dev -dev-no-store-token -dev-root-token-id=demo-root -dev-listen-address=127.0.0.1:8098 >data/openbao.log 2>&1 &
openbao_pid=$!
bao() { BAO_ADDR=http://127.0.0.1:8098 BAO_TOKEN=demo-root data/bin/bao "$@"; }
tries=0
until curl -fsS -o /dev/null http://127.0.0.1:8098/v1/sys/health 2>/dev/null; do
	tries=$((tries + 1))
	if ! kill -0 "$openbao_pid" 2>/dev/null || [ "$tries" -ge 100 ]; then
		echo "OpenBao did not start (is port 8098 in use?); data/openbao.log:" >&2
		cat data/openbao.log >&2
		exit 1
	fi
	sleep 0.1
done
kill -0 "$openbao_pid" 2>/dev/null || { echo "OpenBao exited; data/openbao.log:" >&2; cat data/openbao.log >&2; exit 1; }
random() { head -c 96 /dev/urandom | base64 | tr -d '/+=\n' | cut -c1-40; }
secret() { # secret <path> <property>...: random values, on stdin so ps never shows them
	path=$1 fields=
	shift
	for property in "$@"; do fields="$fields${fields:+,}\"$property\":\"$(random)\""; done
	printf '{%s}' "$fields" | bao kv put -mount=secret "$path" - >/dev/null
}
# Not there on purpose: teams/admins/repos/platform-gitops-deploy, which a
# Repository names, shows as missing.
secret teams/dev/repos/acme-platform token webhookSecret
secret teams/dev/registries/ghcr pull-token
secret teams/dev/apps/receipts/production/database username password
secret teams/dev/apps/receipts/development/database username password
secret teams/admins/repos/platform-gitops token
bao kv metadata put -mount=secret -custom-metadata=rotate-by=2026-06-30 teams/dev/repos/acme-platform >/dev/null   # past: due for a change
bao policy write kigumi - >/dev/null <<'POLICY'
path "secret/metadata/teams/*" { capabilities = ["read", "list"] }
path "secret/subkeys/teams/*" { capabilities = ["read"] }
POLICY
bao policy write dev - >/dev/null <<'POLICY'
path "secret/data/teams/dev/*" { capabilities = ["read"] }
POLICY
(umask 077 && mkdir -p data/openbao &&
	bao token create -orphan -policy=kigumi -ttl=768h -field=token > data/openbao/kigumi-token &&
	bao token create -orphan -policy=dev -ttl=768h -field=token > data/openbao/dev-token)

# githttp, on 127.0.0.1:8091: data/git-docs, read-only, over plain HTTP.
data/bin/githttp --listen 127.0.0.1:8091 --root data >data/githttp.log 2>&1 &
githttp_pid=$!

# mailsink: SMTP on 127.0.0.1:1025, which notify-email sends to. It sends
# nothing on; Notifications → Deliveries shows each email and how it went.
data/bin/mailsink --smtp 127.0.0.1:1025 >data/mailsink.log 2>&1 &
mailsink_pid=$!

# hooksink: webhooks on 127.0.0.1:8092, which notify-webhook sends to. It
# checks each signature and logs the notification to data/hooksink.log.
data/bin/hooksink --listen 127.0.0.1:8092 --secret-file data/webhook-secrets/default/dev/dev-hooks >data/hooksink.log 2>&1 &
hooksink_pid=$!

# tracesink: OTLP/HTTP on 127.0.0.1:4318, which core sends its spans, log
# lines and metrics to (telemetry.endpoint). It keeps the latest in memory and
# lists them at http://127.0.0.1:4318/spans?trace=<id>; smoke checks a trace
# there. It forwards each export to make monitoring's collector, when it runs.
data/bin/tracesink --listen 127.0.0.1:4318 --forward http://127.0.0.1:4320 >data/tracesink.log 2>&1 &
tracesink_pid=$!

# ciissuer: a stand-in CI platform's OpenID Connect issuer on
# 127.0.0.1:8093, which auth-token accepts (federation.issuers): it signs a
# job's ID token for whoever has the request token in data/ci-request-token,
# as GitHub Actions does for a job, and kigumi auth exchange swaps it for a
# token of deploy-bot, whose spec.federation trusts acme/payments' main.
[ -s data/ci-request-token ] || (umask 077 && head -c 24 /dev/urandom | base64 | tr -d '/+=' > data/ci-request-token)
data/bin/ciissuer --listen 127.0.0.1:8093 --request-token-file data/ci-request-token >data/ciissuer.log 2>&1 &
ciissuer_pid=$!

# auditstore: where the audit sinks (audit.sinks) keep core's audit log, as
# a log service would (JSON lines on 127.0.0.1:8094), a syslog server
# (127.0.0.1:8095) and an S3 bucket with Object Lock (127.0.0.1:8096). It
# writes what each gets to data/auditstore: http.jsonl, syslog.log and s3/.
# The S3 keys are the demo's own; auditstore checks none.
[ -s data/s3-access-key ] || (umask 077 && printf '%s\n' DEMOAUDITKEY > data/s3-access-key && head -c 24 /dev/urandom | base64 | tr -d '/+=' > data/s3-secret-key)
data/bin/auditstore --dir data/auditstore >data/auditstore.log 2>&1 &
auditstore_pid=$!

# forge: acme's git host and container registry on https://127.0.0.1:8097,
# a stand-in for GitHub Enterprise and a distribution registry, with a
# certificate of its own in data/forge, which scm trusts (caFile). scm reads
# acme/platform's branches and pull requests from it; asked on /-/push,
# /-/pull or /-/image, it sends the webhook a real one would, to scm or
# registry through core, on /-/analysis SonarQube's, and on /-/sbom Dependency-Track's, which start Workflows' triggers
# (git-catalog/workflows.yaml). State in memory: a restart starts over.
data/bin/forge --listen 127.0.0.1:8097 --tls-dir data/forge \
	--scm-hook http://127.0.0.1:8080/api/_cap/scm.v1/hosts/forge/hooks --scm-secret-file data/scm-secrets/forge-hook \
	--registry-hook http://127.0.0.1:8080/api/_cap/registry.v1/registries/forge/hooks --registry-secret-file data/registry-secrets/forge-hook \
	--registry-read-file data/registry-secrets/forge-read \
	--sonarqube-hook http://127.0.0.1:8080/api/_cap/security-source.v1@sonarqube/tools/forge/hooks --sonarqube-secret-file data/sonarqube-secrets/forge-hook \
	--sonarqube-read-file data/sonarqube-secrets/forge-read \
	--dependencytrack-hook http://127.0.0.1:8080/api/_cap/security-source.v1@dependencytrack/tools/forge/hooks --dependencytrack-secret-file data/dependencytrack-secrets/forge-hook \
	--dependencytrack-read-file data/dependencytrack-secrets/forge-read \
	>data/forge.log 2>&1 &
forge_pid=$!

# scanner: a stand-in for a security scanner in a scheduled job. It asks
# security which images run, scans those at forge, and sends what it found to
# scan-upload, as the service account image-scanner. All of it is made up.
data/bin/scanner >data/scanner.log 2>&1 &
scanner_pid=$!

# Dagu, on 127.0.0.1:8090 with its own sign-in, admin / adminpass. Demo
# only: Dagu reads the password from a file, as a real deployment would, and
# sets it when it first starts (delete data/dagu to start over).
mkdir -p data/dagu
(umask 077 && printf '%s\n' adminpass > data/dagu-admin-password)
cat > data/dagu/config.yaml <<CONFIG
auth:
  mode: builtin
  builtin:
    initial_admin:
      username: admin
      password_file: $(pwd)/data/dagu-admin-password
CONFIG
# Steps see only what a DAG or this file gives them: create-service renders
# templates/ into a directory for each service under data/services, which
# catalog-source-services reads, with gomplate from data/bin.
mkdir -p data/services
# Scheduled DAGs ask kigumi's run gate first (kigumi workflow gate), as the
# workflow-gate service account (policies/workflow-gate.yaml), with the
# token in data/gate-token: smoke makes one. Without it the gate cannot be
# asked, and the DAGs go on, as their --on-error allow says.
cat > data/dagu/base.yaml <<CONFIG
env:
  - TEMPLATES_DIR: $(pwd)/templates
  - SERVICES_DIR: $(pwd)/data/services
  - PATH: $(pwd)/data/bin:\${PATH}
  - KIGUMI_SERVER: http://127.0.0.1:8080
  - KIGUMI_API_TOKEN_FILE: $(pwd)/data/gate-token
  - DEV_SECRETS_TOKEN_FILE: $(pwd)/data/openbao/dev-token
CONFIG
DAGU_HOME="$(pwd)/data/dagu" data/bin/dagu start-all -c data/dagu/config.yaml --port 8090 --dags "$(pwd)/dagu" >data/dagu.log 2>&1 &
dagu_pid=$!
dagu=http://127.0.0.1:8090/api/v1
tries=0
until curl -fsS -o /dev/null "$dagu/health" 2>/dev/null; do
	tries=$((tries + 1))
	if ! kill -0 "$dagu_pid" 2>/dev/null || [ "$tries" -ge 300 ]; then
		echo "Dagu did not start (is port 8090 in use?); data/dagu.log:" >&2
		cat data/dagu.log >&2
		exit 1
	fi
	sleep 0.1
done
kill -0 "$dagu_pid" 2>/dev/null || { echo "Dagu exited; data/dagu.log:" >&2; cat data/dagu.log >&2; exit 1; }
# API key: a developer key (data/dagu-actions-token; operator could do all but
# delete) that workflow-dagu uses to list runs, start them and act on them. It
# is made again when missing or no longer taken. On a new key, every workflow
# runs once so the entity pages have runs to show.
json() { sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }
jwt=
key() { # key <file> <name> <role>: 0 when it made a new key
	if [ -s "$1" ] && curl -fsS -o /dev/null -H "Authorization: Bearer $(cat "$1")" "$dagu/dag-runs?limit=1"; then
		return 1
	fi
	[ -n "$jwt" ] || jwt=$(curl -fsS -H 'Content-Type: application/json' \
		-d '{"username":"admin","password":"adminpass"}' "$dagu/auth/login" | json token)
	k=$(curl -fsS -H "Authorization: Bearer $jwt" -H 'Content-Type: application/json' \
		-d "{\"name\":\"$2\",\"role\":\"$3\",\"allowedSurfaces\":[\"rest_api\"],\"attributionClass\":\"service_account\"}" \
		"$dagu/api-keys" | json key)
	[ -n "$k" ] || { echo "could not create a Dagu API key; data/dagu.log:" >&2; cat data/dagu.log >&2; exit 1; }
	(umask 077 && printf '%s\n' "$k" > "$1")
}
if key data/dagu-actions-token kigumi-demo-actions developer; then
	for dag in dagu/*.yaml; do
		# One with a required parameter and no default, such as create-service,
		# needs its form filled in: Dagu refuses it, and it is left for people.
		curl -fsS -o /dev/null -H "Authorization: Bearer $jwt" -H 'Content-Type: application/json' -d '{}' \
			"$dagu/dags/$(basename "$dag" .yaml)/start" 2>/dev/null ||
			echo "not started: $(basename "$dag" .yaml), which needs its form filled in"
	done
fi

echo "open http://127.0.0.1:8080 (Dex: carol@example.com/carolpass; password: alice/alicepass or bob/bobpass1; or continue as guest)"
echo "Dagu: http://127.0.0.1:8090 (admin/adminpass); OpenBao: http://127.0.0.1:8098 (token demo-root)"
"$kigumi" "${DEMO_COMMAND:-run}" -c "${DEMO_CONFIG:-kigumi.yml}" &
kigumi_pid=$!
wait "$kigumi_pid"
