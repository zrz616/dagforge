.PHONY: build test test-race fmt vet dev-up dev-down k3s-dagger-dry-run k3s-dagger-apply

build:
	go build -o bin/control-plane ./cmd/control-plane
	go build -o bin/worker-agent ./cmd/worker-agent

test:
	go test -v ./...

test-race:
	CGO_ENABLED=1 go test -race -v ./...

fmt:
	gofmt -w .

vet:
	go vet ./...

dev-up:
	docker compose -f deploy/docker-compose.yml up -d

dev-down:
	docker compose -f deploy/docker-compose.yml down

k3s-dagger-dry-run:
	kubectl apply --dry-run=client -f deploy/k3s/dagger-engine/statefulset.yaml

k3s-dagger-apply:
	kubectl apply -f deploy/k3s/dagger-engine/statefulset.yaml
