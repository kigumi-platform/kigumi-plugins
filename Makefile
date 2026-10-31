# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test

build test:
	@for p in $(PLUGINS); do \
		echo "==> $$p: $@"; \
		$(MAKE) -C $$p $@ || exit 1; \
	done
