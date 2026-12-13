# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test fmt agents smoke demo monitoring monitoring-stop

# The plugins build apart, so make -j builds them at once.
build: $(PLUGINS:%=build/%)

build/%:
	@echo "==> $*: build"
	@$(MAKE) -C $* build

# agents fails when AGENTS.md names a make target, a layout path or a file
# that does not exist, so it is updated with the change that breaks it.
agents:
	@fail=0; \
	for t in $$(sed -n 's/^make \([a-z-]*\).*/\1/p' AGENTS.md); do \
		grep -Eq "^([a-z/%-]+ )*$$t( [a-z/%-]+)*:" Makefile || { echo "AGENTS.md: no make target $$t"; fail=1; }; done; \
	for p in $$(sed -n 's/^| `\([^`<]*\)` |.*/\1/p' AGENTS.md) \
		$$(grep -o '`[a-z][a-z0-9_./-]*\.\(md\|go\|yml\)`' AGENTS.md | tr -d '`'); do \
		[ -e "$$p" ] || { echo "AGENTS.md: no such path $$p"; fail=1; }; done; \
	exit $$fail

# fmt fails on any tracked Go file gofmt would change, the sdk and examples
# included, which have no Makefile of their own.
fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

test: fmt agents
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
