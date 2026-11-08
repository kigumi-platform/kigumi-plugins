# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test smoke demo

build test:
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
