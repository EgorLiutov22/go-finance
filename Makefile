DEV_IMAGE := expense-tracker-toolchain
IN_DOCKER := docker run --rm -v "$(CURDIR)":/src -w /src $(DEV_IMAGE)

.PHONY: up down logs public toolchain proto tidy test cover demo clean test-local test-integration metrics

up: ## build and start everything
	@test -f .env || cp .env.example .env
	docker compose up -d --build

down:
	docker compose down

logs:
	docker compose logs -f gateway ledger auth

public: ## start with a public HTTPS tunnel for Google Sheets
	@test -f .env || cp .env.example .env
	docker compose --profile public up -d --build
	@sleep 5; docker compose logs tunnel | grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' | tail -1

toolchain: ## Go + protoc image used for code generation and tests
	docker build --target toolchain -t $(DEV_IMAGE) .

proto: toolchain ## generate gen/ (commit it so IDEs and `go test` work without protoc)
	$(IN_DOCKER) sh -c 'sh scripts/gen-proto.sh && go mod tidy'

test: toolchain ## unit + handler tests with -race, writes cover.out
	$(IN_DOCKER) sh -c 'sh scripts/gen-proto.sh && go mod tidy && \
		go test -race -count=1 -coverprofile=cover.out ./... && \
		go tool cover -func=cover.out | tail -1'

test-integration: ## Testcontainers: real Redis (pause/stop) and PostgreSQL (2 instances); needs Docker
	sh scripts/gen-proto.sh && go mod tidy
	go test -race -count=1 -tags integration ./internal/ledger/...

metrics: ## cache counters from Ledger
	curl -s localhost:9100/metrics | grep ledger_cache

test-local: ## same without Docker (needs protoc + plugins locally)
	sh scripts/gen-proto.sh && go mod tidy
	go test -race -count=1 -coverprofile=cover.out ./...
	go tool cover -func=cover.out | tail -1

cover:
	go tool cover -html=cover.out -o cover.html

demo: ## run the curl scenario against http://localhost:8080
	sh scripts/demo.sh

clean:
	docker compose down -v
	rm -f cover.out cover.html
