.PHONY: check site site-test

# runs what ci runs, for the shared code and then for each bridge.
check:
	$(MAKE) -C core check
	$(MAKE) -C kallisti check
	$(MAKE) -C deltachat check
	$(MAKE) -C matrix check
	$(MAKE) -C peer check
	$(MAKE) -C sshchat check
	$(MAKE) -C irc check
	$(MAKE) -C fediverse check
	$(MAKE) -C xmpp check

# copies the page to dist/site.
site:
	sh site/build.sh

# tests the page in a real browser. it needs node, and CHROMIUM with the path of
# chrome or chromium.
site-test: site
	npm --prefix site ci --ignore-scripts --no-audit --no-fund
	node site/test.cjs
