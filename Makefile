# QR relay, run on this Mac by launchd so it starts at login and comes back
# if it stops.
#
#   make install    build, and register and start the relay with launchd (once)
#   make restart    rebuild and restart it, e.g. after changing the page or the code
#   make stop       stop it until the next `make start` or login
#   make start      start it again
#   make uninstall  stop it and remove it from launchd
#   make status     whether it is running, and whether the POS is connected
#   make logs       follow relay.log
#   make run        run it in this terminal instead (stop the service first)
#   make test       run the tests
#   make web        serve only the page from web/ (no relay), to see how it
#                   looks when the relay can't be reached; WEB_PORT=8091

LABEL  := local.qr-relay
PLIST  := $(HOME)/Library/LaunchAgents/$(LABEL).plist
DOMAIN := gui/$(shell id -u)
BIN    := bin/relay
WEB_PORT ?= 8091

.PHONY: build install check-free restart stop start uninstall status logs run test web

build:
	go build -trimpath -o $(BIN) ./cmd/relay

install: build
	@mkdir -p $(dir $(PLIST))
	sed -e 's|@LABEL@|$(LABEL)|g' -e 's|@DIR@|$(CURDIR)|g' deploy/relay.plist.in > $(PLIST)
	-@launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null; sleep 1
	@$(MAKE) --no-print-directory check-free
	launchctl bootstrap $(DOMAIN) $(PLIST)
	@echo "relay installed; it starts at login. Logs: make logs"
	@sleep 1; tail -n 3 relay.log

# restart installs the service the first time.
restart: build
	@if launchctl print $(DOMAIN)/$(LABEL) >/dev/null 2>&1; then \
		launchctl kickstart -k $(DOMAIN)/$(LABEL) && sleep 1 && tail -n 3 relay.log; \
	else \
		echo "not installed yet: installing"; $(MAKE) --no-print-directory install; \
	fi

# check-free fails if a relay started by hand is still running: it holds
# the ports, so the launchd one could not start.
check-free:
	@pids=$$(pgrep -f 'bin/relay -config'); \
	if [ -n "$$pids" ]; then \
		echo "a relay started by hand is still running:"; \
		ps -o pid=,command= -p $$(echo $$pids | tr ' ' ','); \
		echo "stop it first (kill <pid>), then run this again"; \
		exit 1; \
	fi

stop:
	launchctl bootout $(DOMAIN)/$(LABEL)

start:
	launchctl bootstrap $(DOMAIN) $(PLIST)

uninstall:
	-launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null
	rm -f $(PLIST)

status:
	@launchctl print $(DOMAIN)/$(LABEL) 2>/dev/null | grep -E '^\s*(state|pid|last exit code) =' || echo "not loaded (make install, or make start)"
	@grep -E 'pos: (connected|disconnected)' relay.log | tail -n 1

logs:
	tail -f relay.log

run:
	go run ./cmd/relay -config relay.json

test:
	go test ./...

# web serves the page's files with no relay behind them, so every /api call
# fails and the page shows its "couldn't reach the restaurant" screen. Edits
# to web/ show on reload. The ?t= value only has to be non-empty.
web:
	@echo "open http://localhost:$(WEB_PORT)/?t=test  (Ctrl-C to stop)"
	python3 -m http.server $(WEB_PORT) --bind 127.0.0.1 --directory web
