.PHONY: build test integration fmt fix lint deadcode vuln proto sqlc sqlc-diff up down logs migrate-up migrate-down migrate-status token lag replay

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
	golangci-lint run && buf lint api && $(MAKE) sqlc-diff

deadcode:
	go run golang.org/x/tools/cmd/deadcode@v0.54.0 -test -tags integration ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

proto:
	buf generate --template api/buf.gen.yaml api

sqlc:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.32.0 generate

sqlc-diff:
	go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.32.0 diff

up:
	docker compose up --build -d

down:
	docker compose down

logs:
	docker compose logs -f

migrate-up:
	docker compose run --rm migrate up

migrate-down:
	docker compose run --rm migrate down

migrate-status:
	docker compose run --rm migrate status

token:
	@set -a && . ./.env && go run ./cmd/token

# The consumer's share group, as seen by Kafka's own CLI.
share_groups := docker compose exec kafka-1 /opt/kafka/bin/kafka-share-groups.sh \
	--bootstrap-server localhost:9092 --group storefront.inventory

lag:
	$(share_groups) --describe

replay:
	docker compose stop event-consumer
	$(share_groups) --reset-offsets --topic storefront.product --to-earliest --execute
	docker compose start event-consumer
