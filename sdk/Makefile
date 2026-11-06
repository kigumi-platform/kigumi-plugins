# Runs the same target in every SDK directory that has a Makefile.
SDKS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: build test

build test:
	@for d in $(SDKS); do \
		echo "==> sdk/$$d: $@"; \
		$(MAKE) -C $$d $@ || exit 1; \
	done
