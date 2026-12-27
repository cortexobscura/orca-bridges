.PHONY: check

# runs what ci runs, for the shared code and then for each bridge.
check:
	$(MAKE) -C core check
	$(MAKE) -C kallisti check
	$(MAKE) -C deltachat check
