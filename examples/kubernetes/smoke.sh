#!/bin/bash
# Installs core's Helm chart with values.yaml on minikube and checks it as its
# users would: sign in, upgrade, break the config and lose a replica while in
# use. make helm-smoke runs it after make bundle.
#
# It needs minikube running (profile $MINIKUBE_PROFILE, default minikube) with
# a default StorageClass that suits several nodes, and never starts, stops or
# sets up a cluster. It works in the namespaces kigumi-smoke and
# kigumi-smoke-outside, and deletes only those, and only if it made them.
set -euo pipefail
cd "$(dirname "$0")"
profile=${MINIKUBE_PROFILE:-minikube}
ns=kigumi-smoke
chart=${KIGUMI_DIR:-../../../kigumi}/charts/kigumi
stop() { echo "helm-smoke: $*" >&2; exit 1; }
for tool in minikube kubectl helm openssl curl; do command -v $tool >/dev/null || stop "$tool is not installed"; done
[ -f "$chart/Chart.yaml" ] || stop "no chart at $chart: set KIGUMI_DIR to core's repository"
minikube -p "$profile" status >/dev/null 2>&1 || stop "minikube is not running: minikube start -p $profile"

# Every call names the cluster, whatever the current context is.
c() { kubectl --context "$profile" "$@"; }
k() { c -n $ns "$@"; }
h() { helm --kube-context "$profile" -n $ns "$@"; }
c get storageclass -o 'jsonpath={.items[*].metadata.annotations}' | grep -q 'is-default-class":"true"' ||
	stop "no default StorageClass: minikube addons enable storage-provisioner-rancher"

work=$(mktemp -d)
traffic=
ours() { [ "$(c get namespace "$1" -o 'jsonpath={.metadata.labels.made-by}' 2>/dev/null)" = helm-smoke ]; }
drop() { for n in $ns $ns-outside; do if ours $n; then c delete namespace $n --timeout=90s >/dev/null; fi; done; }
cleanup() {
	[ -z "$traffic" ] || kill "$traffic" 2>/dev/null || true
	drop || true
	rm -r "${work:?}"
}
trap cleanup EXIT
step() { echo "helm-smoke: ${SECONDS}s $*"; }
fail() {
	echo "helm-smoke: FAILED: $*" >&2
	k get pods -o wide >&2 || true
	k get events --field-selector type=Warning --sort-by=.lastTimestamp 2>/dev/null | tail -8 >&2 || true
	k logs -l app.kubernetes.io/component=core --tail=60 --prefix 2>/dev/null | grep -E '"(WARN|ERROR)"|error:' | tail -12 >&2 || true
	exit 1
}

drop # what a run that was killed left
for n in $ns $ns-outside; do
	! c get namespace $n >/dev/null 2>&1 || stop "the namespace $n is there, and this test did not make it"
	c create namespace $n >/dev/null; c label namespace $n made-by=helm-smoke >/dev/null
done
# The strictest standard for pods: what it refuses fails the install.
c label namespace $ns pod-security.kubernetes.io/enforce=restricted >/dev/null

# The image is tagged with its id, so nodes never run an older build.
engine=podman; ! docker image inspect localhost/kigumi-bundle:local >/dev/null 2>&1 || engine=docker
id=$($engine image inspect -f '{{.Id}}' localhost/kigumi-bundle:local 2>/dev/null) || stop "no image: make bundle first"
id=${id#sha256:}; tag=smoke-${id:0:12}
if ! minikube -p "$profile" image ls | grep -q "kigumi-bundle:$tag"; then
	step "loading the image"
	$engine tag localhost/kigumi-bundle:local localhost/kigumi-bundle:"$tag"
	$engine save localhost/kigumi-bundle:"$tag" -o "$work/image.tar" 2>/dev/null || stop "the image can't be saved"
	minikube -p "$profile" image load "$work/image.tar"
	$engine untag localhost/kigumi-bundle:"$tag" 2>/dev/null || $engine rmi localhost/kigumi-bundle:"$tag" >/dev/null
	for old in $(minikube -p "$profile" image ls | grep 'kigumi-bundle:smoke-' | grep -v ":$tag"); do
		minikube -p "$profile" image rm "$old" >/dev/null 2>&1 || true; done
fi

step "installing"
./make-secrets.sh | k create -f - >/dev/null
k apply -f postgres.yaml >/dev/null
k rollout status statefulset/postgres --timeout=120s >/dev/null || fail "PostgreSQL did not start"
values=(-f values.yaml --set image.registry=localhost --set "image.tag=$tag" --set service.type=NodePort)
upgrade() { h upgrade --install kigumi "$chart" "${values[@]}" "$@" --wait --timeout 150s >/dev/null 2>"$work/helm" || fail "$(cat "$work/helm")"; }
upgrade
h test kigumi >/dev/null || fail "helm test"

step "signing in"
printf 'smoke-pass-1\nsmoke-pass-1\n' | k exec -i kigumi-0 -- \
	kigumi plugins exec -c /etc/kigumi/kigumi.yml auth-basic users add admin --groups admins >/dev/null 2>&1 || fail "adding an admin"
base=http://$(minikube -p "$profile" ip):$(k get service kigumi -o 'jsonpath={.spec.ports[0].nodePort}')
list=/api/_cap/catalog.v1/entities
code() { curl -s -m 4 -o /dev/null -w '%{http_code}' "$@" || true; }
[ "$(code -u admin:smoke-pass-1 "$base$list")" = 200 ] || fail "an admin can't read the catalog"
[ "$(code "$base$list")" = 401 ] || fail "the catalog is open to people who did not sign in"
i=0; until k exec kigumi-0 -- kigumi plugins health >"$work/plugins" 2>&1 && ! grep -vq ' ready$' "$work/plugins"; do
	i=$((i+1)); [ $i -lt 20 ] || fail "not every plugin is ready: $(cat "$work/plugins")"; sleep 2; done

step "checking who may connect"
probe() { c -n $ns-outside run "probe-$1" --rm -i --quiet --restart=Never --image=docker.io/library/postgres:17-alpine --command -- \
	sh -c "nc -z -w 4 $2 $3 && echo open || echo blocked" 2>/dev/null | tail -1 > "$work/$1"; }
probe core kigumi.$ns 80 & probe plugin kigumi-notifications.$ns 8080 & probe metrics kigumi-replicas.$ns 9100 & wait
[ "$(cat "$work/core") $(cat "$work/plugin") $(cat "$work/metrics")" = "open blocked blocked" ] ||
	fail "from another namespace: core $(cat "$work/core"), a plugin $(cat "$work/plugin"), metrics $(cat "$work/metrics"); want open, blocked, blocked"

# From here on somebody uses it.
( while :; do echo "$(date +%T) $(code -u admin:smoke-pass-1 "$base$list")"; sleep 0.2; done > "$work/requests" ) &
traffic=$!
sleep 2
from=1
since() { tail -n +"$from" "$work/requests"; }
check() { # at most $1 failures since the last check
	sleep 1; local n; n=$(since | grep -vc ' 200$' || true)
	[ "$(since | wc -l)" -gt 0 ] || fail "$2: nothing was asked"
	[ "$n" -le "$1" ] || fail "$2: $n of $(since | wc -l) requests failed: $(since | grep -v ' 200$' | head -5 | tr '\n' ' ')"
	echo "helm-smoke: ${SECONDS}s $2: $n of $(since | wc -l) requests failed"
	from=$(($(wc -l < "$work/requests") + 1))
}
uid() { k get pod kigumi-0 -o 'jsonpath={.metadata.uid}'; }

before=$(uid); upgrade --set config.timezone=Asia/Tokyo
[ "$(uid)" != "$before" ] || fail "a new config did not restart core"
check 0 "a new config"

h upgrade kigumi "$chart" "${values[@]}" --set config.server.nonsense=1 >/dev/null
i=0; until k logs kigumi-1 --tail=3 2>/dev/null | grep -q 'server.nonsense: unknown key'; do
	i=$((i+1)); [ $i -lt 40 ] || fail "core did not refuse a wrong config"; sleep 1; done
[ "$(k get pod kigumi-0 -o 'jsonpath={.status.containerStatuses[0].ready}')" = true ] || fail "a wrong config went past the first replica"
h rollback kigumi >/dev/null; k rollout status statefulset/kigumi --timeout=120s >/dev/null || fail "the rollback did not get ready"
check 0 "a wrong config, and back"

k patch secret kigumi-plugin-tokens --type=merge -p "{\"stringData\":{\"catalog\":\"$(openssl rand -hex 32)\"}}" >/dev/null
upgrade --set plugins.catalog.enabled=true --set 'plugins.catalog.secrets={postgres-ca}'
check 0 "the catalog into its own pods"

before=$(uid); k delete pod kigumi-0 --grace-period=0 --force >/dev/null 2>&1
i=0; until [ "$(uid 2>/dev/null)" != "$before" ] && k wait --for=condition=Ready pod/kigumi-0 --timeout=5s >/dev/null 2>&1; do
	i=$((i+1)); [ $i -lt 20 ] || fail "a killed replica did not come back"; sleep 1; done
check 10 "a killed replica"
echo "helm-smoke: ok"
