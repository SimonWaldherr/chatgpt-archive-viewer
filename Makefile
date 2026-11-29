GO ?= go
.PHONY: build test check format release
build:
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/cav ./cmd/cav
test:
	$(GO) test ./...
	npm test
check:
	$(GO) vet ./...
	$(GO) test -race ./...
	npm test
format:
	$(GO) fmt ./...
release:
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -o dist/cav-darwin-arm64 ./cmd/cav
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -o dist/cav-darwin-amd64 ./cmd/cav
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -o dist/cav-linux-amd64 ./cmd/cav
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -o dist/cav-linux-arm64 ./cmd/cav
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -o dist/cav-windows-amd64.exe ./cmd/cav
