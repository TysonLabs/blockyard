.PHONY: all vet test test-js build css vendor css-check run clean

VERSION := $(shell git describe --tags --always 2>/dev/null || echo dev)

all: vet test build

vet:
	go vet ./...

test:
	sh deploy/macos/blockyard-host_test.sh
	go test -race ./...

# The painter's key handling, tested with Node's own test runner (no packages).
test-js:
	node --test tools/creator_keys_test.cjs

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/blockyard ./cmd/blockyard

# Compile Tailwind: tools/css/input.css -> web/static/css/tw.css. The output
# is committed, so `go build` needs no Node. Run it after changing a class in
# a template, in web/static/js or in input.css.
css:
	cd tools/css && npm install --no-audit --no-fund --loglevel=error
	cd tools/css && npx @tailwindcss/cli -i input.css -o ../../web/static/css/tw.css --minify

# Copy Alpine.js, the Inter font and the Heroicons partials out of
# node_modules into web/. The outputs are committed.
vendor:
	cd tools/css && npm install --no-audit --no-fund --loglevel=error
	cd tools/css && node vendor.mjs

# Fails when the committed tw.css is not what the sources compile to.
css-check: css
	git diff --exit-code -- web/static/css/tw.css

run: build
	./bin/blockyard serve

clean:
	rm -rf bin
