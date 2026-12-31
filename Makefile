.PHONY: build test integration fmt fix lint deadcode vuln proto sqlc sqlc-diff up down migrate-up migrate-down migrate-status token admin-token lag k8s-lint

export COMPOSE_ENV_FILES := env/.env

build:
	go build ./...

test:
	go test -race ./...

integration:
	go test -race -tags integration ./...

fmt:
	golangci-lint fmt

fix:
	go fix -tags integration ./... && golangci-lint run --fix

lint:
	@golangci-lint run && buf lint api && $(MAKE) sqlc-diff k8s-lint

deadcode:
	go run golang.org/x/tools/cmd/deadcode@v0.54.0 -test -tags integration ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

proto:
	buf generate --template api/buf.gen.yaml api

sqlc := go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.32.0

sqlc:
	$(sqlc) generate

sqlc-diff:
	@$(sqlc) diff

up:
	docker compose up --build -d

down:
	docker compose down

migrate-up:
	docker compose run --build --rm migrate up

migrate-down:
	docker compose run --build --rm migrate down

migrate-status:
	docker compose run --build --rm migrate status

token:
	@set -a && . ./env/.env && go run ./cmd/dev-token -sub "$(SUB)"

admin-token:
	@set -a && . ./env/.env && go run ./cmd/dev-token -admin -sub "$(SUB)"

lag:
	kaf -b localhost:29092 group describe storefront.inventory

k8s-lint:
	@kubectl kustomize k8s/base > /dev/null
	@kubectl kustomize k8s/migrate > /dev/null
	@kubectl kustomize k8s/api-server > /dev/null
	@kubectl kustomize k8s/event-consumer > /dev/null
	@out=$$(kube-linter lint --config k8s/.kube-linter.yaml k8s); code=$$?; echo "$$out" | tail -n +3; exit $$code
