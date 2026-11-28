#!/bin/sh
# Starts Prometheus and Grafana for the demo, in containers (podman, else
# docker): Prometheus scrapes core's metrics at 127.0.0.1:9100 and evaluates
# kigumi's alert and SLO rules, and Grafana opens on kigumi's dashboard. The
# rules and the dashboard are core's (its monitoring folder), copied afresh
# at each start, so they are never out of date. `make monitoring` runs it,
# again to restart; `make monitoring-stop` (this script with stop) ends both.
#
# Both listen on 127.0.0.1 only. Grafana shows dashboards to anyone who
# reaches it, without signing in, and lets no one change them: there is no
# sign-in form or basic auth, its admin password is random and kept in
# data/monitoring, and it never calls out (updates, news, plugin installs).
# The containers share the host's network to reach the demo, so this needs
# Linux. Metrics start afresh with each start.
set -eu
cd "$(dirname "$0")"

prometheus_image=docker.io/prom/prometheus:v3.4.1
grafana_image=docker.io/grafana/grafana:12.0.2
prometheus_port=${PROMETHEUS_PORT:-9090}
grafana_port=${GRAFANA_PORT:-3000}
names="kigumi-demo-prometheus kigumi-demo-grafana"

if command -v podman >/dev/null 2>&1; then
	run=podman
elif command -v docker >/dev/null 2>&1; then
	run=docker
else
	echo "monitoring needs podman or docker" >&2
	exit 1
fi

for name in $names; do
	$run rm -f "$name" >/dev/null 2>&1 || true
done
if [ "${1:-}" = stop ]; then
	echo "monitoring stopped"
	exit 0
fi

for port in "$prometheus_port" "$grafana_port"; do
	if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
		echo "something is listening on 127.0.0.1:$port: stop it, or set PROMETHEUS_PORT or GRAFANA_PORT" >&2
		exit 1
	fi
done

# Core's monitoring folder, from the kigumi module the plugins build with:
# ../kigumi, or whatever GOWORK or a replace points at.
spec=$(cd ../../sdk/go && go list -m -f '{{.Dir}}' kigumi.sadman.xyz/kigumi/spec)
core=$(dirname "$spec")/monitoring
if [ ! -f "$core/prometheus/kigumi-rules.yml" ] || [ ! -f "$core/grafana/kigumi.json" ]; then
	echo "no rules or dashboard in $core: update kigumi" >&2
	exit 1
fi

dir=data/monitoring
mkdir -p "$dir"
chmod 700 "$dir"
rm -rf "$dir/rules" "$dir/grafana"
mkdir -p "$dir/rules" "$dir/grafana/datasources" "$dir/grafana/dashboards" "$dir/grafana/dashboard-files"
cp "$core/prometheus/kigumi-rules.yml" "$dir/rules/"
cp "$core/grafana/kigumi.json" "$dir/grafana/dashboard-files/"

cat >"$dir/prometheus.yml" <<EOF
global: {scrape_interval: 15s, evaluation_interval: 15s}
rule_files: [/etc/prometheus/rules/*.yml]
scrape_configs:
  - job_name: kigumi
    static_configs: [{targets: ["127.0.0.1:9100"]}] # telemetry.metrics.listen in kigumi.yml
EOF
cat >"$dir/grafana/datasources/prometheus.yml" <<EOF
apiVersion: 1
datasources:
  - {name: Prometheus, uid: kigumi-prometheus, type: prometheus, access: proxy, url: "http://127.0.0.1:$prometheus_port", isDefault: true, editable: false}
EOF
cat >"$dir/grafana/dashboards/kigumi.yml" <<EOF
apiVersion: 1
providers:
  - {name: kigumi, type: file, allowUiUpdates: false, options: {path: /var/lib/grafana/dashboard-files}}
EOF
# Readable by Grafana's user in its container; the folder keeps it from
# other users here.
if [ ! -s "$dir/grafana-admin-password" ]; then
	head -c 24 /dev/urandom | base64 | tr -d '/+=\n' >"$dir/grafana-admin-password"
fi
chmod 644 "$dir/grafana-admin-password"

$run run -d --rm --name kigumi-demo-prometheus --network host \
	-v "$PWD/$dir/prometheus.yml:/etc/prometheus/prometheus.yml:ro,Z" \
	-v "$PWD/$dir/rules:/etc/prometheus/rules:ro,Z" \
	"$prometheus_image" \
	--config.file=/etc/prometheus/prometheus.yml \
	--web.listen-address="127.0.0.1:$prometheus_port" >/dev/null

$run run -d --rm --name kigumi-demo-grafana --network host \
	-v "$PWD/$dir/grafana/datasources:/etc/grafana/provisioning/datasources:ro,Z" \
	-v "$PWD/$dir/grafana/dashboards:/etc/grafana/provisioning/dashboards:ro,Z" \
	-v "$PWD/$dir/grafana/dashboard-files:/var/lib/grafana/dashboard-files:ro,Z" \
	-v "$PWD/$dir/grafana-admin-password:/run/secrets/grafana-admin-password:ro,Z" \
	-e GF_SERVER_HTTP_ADDR=127.0.0.1 \
	-e GF_SERVER_HTTP_PORT="$grafana_port" \
	-e GF_SECURITY_ADMIN_PASSWORD__FILE=/run/secrets/grafana-admin-password \
	-e GF_AUTH_ANONYMOUS_ENABLED=true \
	-e GF_AUTH_ANONYMOUS_ORG_ROLE=Viewer \
	-e GF_AUTH_DISABLE_LOGIN_FORM=true \
	-e GF_AUTH_BASIC_ENABLED=false \
	-e GF_ANALYTICS_REPORTING_ENABLED=false \
	-e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
	-e GF_ANALYTICS_CHECK_FOR_PLUGIN_UPDATES=false \
	-e GF_NEWS_NEWS_FEED_ENABLED=false \
	-e GF_PLUGINS_PREINSTALL_DISABLED=true \
	-e GF_DASHBOARDS_DEFAULT_HOME_DASHBOARD_PATH=/var/lib/grafana/dashboard-files/kigumi.json \
	"$grafana_image" >/dev/null

ready() {
	i=0
	until curl -sf -o /dev/null --max-time 2 "$1"; do
		i=$((i + 1))
		if [ "$i" -ge 60 ]; then
			echo "$2 did not start; see: $run logs $3" >&2
			exit 1
		fi
		sleep 1
	done
}
ready "http://127.0.0.1:$prometheus_port/-/ready" Prometheus kigumi-demo-prometheus
ready "http://127.0.0.1:$grafana_port/api/health" Grafana kigumi-demo-grafana

echo "Prometheus: http://127.0.0.1:$prometheus_port (alerts: /alerts)"
echo "Grafana:    http://127.0.0.1:$grafana_port"
if ! curl -s -o /dev/null --max-time 2 http://127.0.0.1:9100/metrics; then
	echo "the demo is not running: start it with make demo; Prometheus reads it once it is"
fi
