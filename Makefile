.DEFAULT_GOAL := build

NPM ?= npm

.PHONY: build dev preview wasm install check test test-browser coverage

# Keep fresh checkouts usable without reinstalling dependencies on every build.
node_modules/.package-lock.json: package.json package-lock.json
	$(NPM) ci --ignore-scripts

install:
	$(NPM) ci --ignore-scripts

build: node_modules/.package-lock.json
	$(NPM) run build

wasm: node_modules/.package-lock.json
	$(NPM) run build:wasm

dev: node_modules/.package-lock.json wasm
	$(NPM) run dev

preview: build
	$(NPM) run preview

check: node_modules/.package-lock.json
	$(NPM) run check
	cd engine && GOWORK=off go vet ./...
	cd server && GOWORK=off go vet ./...

test: node_modules/.package-lock.json
	$(NPM) test
	$(NPM) run test:release
	cd engine && GOWORK=off go test -race ./...
	cd server && GOWORK=off go test -race ./...

test-browser: build
	node engine/wasm-smoke.cjs
	$(NPM) run test:browser
	$(NPM) run test:production

# Scoreboard of the query translation on the local corpora; writes engine/coverage.json.
coverage:
	cd engine && GOWORK=off go run ./cmd/coverage -out coverage.json
