# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test smoke

build test:
	@for p in $(PLUGINS); do \
		echo "==> $$p: $@"; \
		$(MAKE) -C $$p $@ || exit 1; \
	done

# Runs the demo with the contract check in enforce mode, drives every plugin
# through it and fails on any contract violation. Builds kigumi from ../kigumi
# unless KIGUMI is set; needs the demo's ports free. See examples/demo/smoke.sh.
smoke:
	examples/demo/smoke.sh
