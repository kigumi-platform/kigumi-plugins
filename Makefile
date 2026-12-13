# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test fmt smoke demo monitoring monitoring-stop

# The plugins build apart, so make -j builds them at once.
build: $(PLUGINS:%=build/%)

build/%:
	@echo "==> $*: build"
	@$(MAKE) -C $* build

# fmt fails on any tracked Go file gofmt would change, the sdk and examples
# included, which have no Makefile of their own.
fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

test: fmt
	@for p in $(PLUGINS); do \
		echo "==> $$p: $@"; \
		$(MAKE) -C $$p $@ || exit 1; \
	done

# Both run kigumi from KIGUMI, else built from ../kigumi, else from PATH.

# Runs the demo: every plugin, sample data and test users at
# http://127.0.0.1:8080. Ctrl-C stops it. See examples/demo/README.md.
demo:
	examples/demo/run.sh

# Runs the demo with the contract check in enforce mode, drives every plugin
# through it and fails on any contract violation. Needs the demo's ports
# free. See examples/demo/smoke.sh.
smoke:
	examples/demo/smoke.sh

# Starts Prometheus, with kigumi's alert and SLO rules, and Grafana, with
# kigumi's dashboard, for the demo: podman or docker, Linux only, on
# 127.0.0.1:9090 and 127.0.0.1:3000. See examples/demo/monitoring.sh.
monitoring:
	examples/demo/monitoring.sh

monitoring-stop:
	examples/demo/monitoring.sh stop
