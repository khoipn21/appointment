.PHONY: build test vet integration verify

build:
	go build -o bin/scheduler ./cmd/scheduler

test:
	go test ./...

vet:
	go vet -tags=integration ./...

integration:
	sh scripts/integration.sh

verify: vet build test integration
