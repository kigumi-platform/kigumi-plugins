#!/bin/sh
# Starts an OpenTelemetry Collector, Prometheus and Grafana for the demo, in
# containers (podman, else docker), as push mode runs in production: core
# pushes its metrics over OTLP (telemetry.metrics.otlp) to tracesink, which
# forwards them to the collector on 127.0.0.1:4320, which writes them to
# Prometheus's OTLP receiver. Nothing scrapes. Prometheus stores them and
# evaluates kigumi's alert and SLO rules, and Grafana opens on kigumi's
# dashboard. The collector stores nothing: spans and log lines stay in
# tracesink, which has them already. The
# rules and the dashboard are core's (its monitoring folder), copied afresh
# at each start, so they are never out of date. `make monitoring` runs it,
# again to restart; `make monitoring-stop` (this script with stop) ends them.
#
# All listen on 127.0.0.1 only. Grafana shows dashboards to anyone who
# reaches it, without signing in, and lets no one change them: there is no
# sign-in form or basic auth, its admin password is random and kept in
# data/monitoring, and it never calls out (updates, news, plugin installs).
# The containers share the host's network to reach the demo, so this needs
# Linux. Metrics start afresh with each start.
set -eu
cd "$(dirname "$0")"

collector_image=docker.io/otel/opentelemetry-collector:0.165.0
prometheus_image=docker.io/prom/prometheus:v3.4.1
grafana_image=docker.io/grafana/grafana:12.0.2
prometheus_port=${PROMETHEUS_PORT:-9090}
grafana_port=${GRAFANA_PORT:-3000}
collector_port=4320 # tracesink --forward in run.sh
names="kigumi-demo-collector kigumi-demo-prometheus kigumi-demo-grafana"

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

for port in "$collector_port" "$prometheus_port" "$grafana_port"; do
	if curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$port/"; then
		echo "something is listening on 127.0.0.1:$port: stop it, or set PROMETHEUS_PORT or GRAFANA_PORT" >&2
		exit 1
	fi
done

# Core's monitoring folder, from the kigumi module the plugins build with:
# ../kigumi, or whatever GOWORK or a replace points at. A release takes spec
# alone, from Go's module cache, so there it is ../kigumi.
spec=$(cd ../../sdk/go && go list -m -f '{{.Dir}}' kigumi.sadman.xyz/kigumi/spec)
core=$(dirname "$spec")/monitoring
[ -d "$core" ] || core=../../../kigumi/monitoring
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

cat >"$dir/collector.yml" <<EOF
receivers:
  otlp:
    protocols:
      http: {endpoint: "127.0.0.1:$collector_port"}
processors:
  memory_limiter: {check_interval: 1s, limit_percentage: 80, spike_limit_percentage: 20}
  batch: {}
exporters:
  otlp_http/prometheus:
    metrics_endpoint: "http://127.0.0.1:$prometheus_port/api/v1/otlp/v1/metrics"
  nop: {} # where Tempo's and Loki's exporters go; the demo has no store for them
service:
  pipelines:
    metrics:
      receivers: [otlp]
      processors: [memory_limiter, batch]
      exporters: [otlp_http/prometheus]
    traces:
      receivers: [otlp]
      processors: [memory_limiter, batch]
      exporters: [nop]
    logs:
      receivers: [otlp]
      processors: [memory_limiter, batch]
      exporters: [nop]
  telemetry:
    metrics: {level: none} # its own metrics, on :8888 otherwise
EOF
# Nothing to scrape: the collector writes to the OTLP receiver, which names
# a series's job for its service.name (kigumi). The receiver keeps counters'
# _total and units' suffixes, the names core serves on :9100.
cat >"$dir/prometheus.yml" <<EOF
global: {evaluation_interval: 15s}
rule_files: [/etc/prometheus/rules/*.yml]
otlp:
  translation_strategy: UnderscoreEscapingWithSuffixes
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
	--web.listen-address="127.0.0.1:$prometheus_port" \
	--web.enable-otlp-receiver \
	--enable-feature=exemplar-storage >/dev/null

$run run -d --rm --name kigumi-demo-collector --network host \
	-v "$PWD/$dir/collector.yml:/etc/otelcol/config.yaml:ro,Z" \
	"$collector_image" --config=/etc/otelcol/config.yaml >/dev/null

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
# The OTLP receiver answers 405 to a GET, once it is up.
i=0
until [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 "http://127.0.0.1:$collector_port/v1/metrics")" = 405 ]; do
	i=$((i + 1))
	if [ "$i" -ge 60 ]; then
		echo "the collector did not start; see: $run logs kigumi-demo-collector" >&2
		exit 1
	fi
	sleep 1
done

echo "Collector:  http://127.0.0.1:$collector_port (OTLP/HTTP, metrics from tracesink)"
echo "Prometheus: http://127.0.0.1:$prometheus_port (alerts: /alerts)"
echo "Grafana:    http://127.0.0.1:$grafana_port"
if ! curl -s -o /dev/null --max-time 2 http://127.0.0.1:9100/metrics; then
	echo "the demo is not running: start it with make demo; its metrics arrive once it is"
fi
