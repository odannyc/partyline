# Party Line — developer helper targets.
#
# These are thin wrappers around the tools the project already uses (go,
# golang-migrate, sqlc, docker compose, npm). CLI tools are invoked via
# `go run <pkg>@<version>` so there is nothing to install globally — the first
# run downloads and caches them through the Go module cache.
#
# Common flows:
#   make dev-db          # start Postgres in Docker and apply migrations
#   make run             # run the backend natively against that DB
#   make frontend-dev    # run the Vite dev server (separate terminal)
#   make up              # bring the whole stack up via docker compose + migrate
#   make up-lan          # same, reachable from another computer on the LAN
#   make test            # backend + frontend tests
#
# Override the database connection for any migrate target, e.g.:
#   make migrate.up DATABASE_URL=postgres://user:pass@host:5432/db?sslmode=disable

# ---- configuration ----------------------------------------------------------

# Pinned tool versions. golang-migrate's CLI lives under .../v4/cmd/migrate.
MIGRATE_VERSION ?= v4.18.1
SQLC_VERSION    ?= v1.27.0

MIGRATE := go run -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate@$(MIGRATE_VERSION)
SQLC    := go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)

MIGRATIONS_DIR ?= migrations

# Local DB URL: the published Postgres port from docker-compose.yml. Used by the
# migrate targets and `make run`. Override via the environment or `make VAR=...`.
DATABASE_URL ?= postgres://partyline:partyline@localhost:5432/partyline?sslmode=disable

# Number of steps for migrate.down (default 1 so `make migrate.down` is safe).
N ?= 1

.DEFAULT_GOAL := help

# ---- help -------------------------------------------------------------------

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z0-9_.-]+:.*?## ' $(MAKEFILE_LIST) \
		| sort \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'

# ---- migrations -------------------------------------------------------------

.PHONY: migrate.up
migrate.up: ## Apply all up migrations
	$(MIGRATE) -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" up

.PHONY: migrate.down
migrate.down: ## Roll back N migrations (default N=1); e.g. make migrate.down N=1
	$(MIGRATE) -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" down $(N)

.PHONY: migrate.drop
migrate.drop: ## Drop everything in the database (DESTRUCTIVE — asks migrate to confirm)
	$(MIGRATE) -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" drop

.PHONY: migrate.version
migrate.version: ## Print the current migration version / dirty state
	$(MIGRATE) -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" version

.PHONY: migrate.force
migrate.force: ## Force the migration version (recovers from dirty state); make migrate.force V=1
	@test -n "$(V)" || { echo "usage: make migrate.force V=<version>"; exit 1; }
	$(MIGRATE) -path $(MIGRATIONS_DIR) -database "$(DATABASE_URL)" force $(V)

.PHONY: migrate.new
migrate.new: ## Create a new timestamped migration pair; make migrate.new NAME=add_members
	@test -n "$(NAME)" || { echo "usage: make migrate.new NAME=<snake_case_name>"; exit 1; }
	$(MIGRATE) create -ext sql -dir $(MIGRATIONS_DIR) -seq $(NAME)

# ---- database lifecycle (docker) --------------------------------------------

.PHONY: db.up
db.up: ## Start only Postgres in the background
	docker compose up -d postgres

.PHONY: db.down
db.down: ## Stop Postgres (keeps the data volume)
	docker compose stop postgres

.PHONY: db.reset
db.reset: ## Recreate Postgres from scratch (DESTRUCTIVE — drops the data volume) and re-migrate
	docker compose rm -sfv postgres
	docker volume rm -f party-line_pgdata 2>/dev/null || true
	$(MAKE) dev-db

.PHONY: dev-db
dev-db: db.up ## Start Postgres and wait for health, then apply migrations
	@echo "waiting for postgres to become healthy..."
	@until [ "$$(docker inspect -f '{{.State.Health.Status}}' party-line-postgres-1 2>/dev/null)" = "healthy" ]; do \
		sleep 1; \
	done
	$(MAKE) migrate.up

# ---- sqlc -------------------------------------------------------------------

.PHONY: sqlc
sqlc: ## Regenerate the sqlc code from migrations/queries
	$(SQLC) generate

.PHONY: sqlc.vet
sqlc.vet: ## Validate sqlc config and queries without writing output
	$(SQLC) vet

# ---- backend ----------------------------------------------------------------

# Local values for `make run` (a native backend against the compose Postgres and
# LiveKit). The backend has no environment-specific defaults in code, so they
# are configuration here, like docker-compose.yml. Override any via the
# environment or `make run VAR=...`.
RUN_LIVEKIT_URL        ?= ws://localhost:7880
RUN_LIVEKIT_PUBLIC_URL ?= ws://localhost:7880
RUN_LIVEKIT_API_KEY    ?= devkey
RUN_LIVEKIT_API_SECRET ?= devsecret
RUN_WS_ORIGINS         ?= localhost:5173,127.0.0.1:5173,localhost:8080,127.0.0.1:8080

.PHONY: run
run: ## Run the backend natively (auto-migrates + seeds) against the compose Postgres/LiveKit
	PARTYLINE_DATABASE_URL="$(DATABASE_URL)" \
	PARTYLINE_LIVEKIT_URL="$(RUN_LIVEKIT_URL)" \
	PARTYLINE_LIVEKIT_PUBLIC_URL="$(RUN_LIVEKIT_PUBLIC_URL)" \
	PARTYLINE_LIVEKIT_API_KEY="$(RUN_LIVEKIT_API_KEY)" \
	PARTYLINE_LIVEKIT_API_SECRET="$(RUN_LIVEKIT_API_SECRET)" \
	PARTYLINE_ALLOWED_WS_ORIGINS="$(RUN_WS_ORIGINS)" \
	PARTYLINE_SEED_DEMO=true \
	PARTYLINE_WS_ALLOW_PRIVATE_LAN=true \
	PARTYLINE_COOKIE_SECURE=false \
	go run ./cmd/server

.PHONY: build
build: ## Build the backend binary into ./bin/party-line
	go build -o bin/party-line ./cmd/server

.PHONY: test
test: test.go test.frontend ## Run all tests (backend + frontend)

.PHONY: test.go
test.go: ## Run backend unit tests
	go test ./...

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run ./...

.PHONY: tidy
tidy: ## Tidy go modules
	go mod tidy

# ---- frontend ---------------------------------------------------------------

.PHONY: frontend-install
frontend-install: ## Install frontend dependencies
	cd frontend && npm install

.PHONY: frontend-dev
frontend-dev: ## Run the Vite dev server (proxies /api → :8080)
	cd frontend && npm run dev

.PHONY: frontend-build
frontend-build: ## Build the frontend
	cd frontend && npm run build

.PHONY: test.frontend
test.frontend: ## Run frontend tests
	cd frontend && npm run test

# ---- full stack -------------------------------------------------------------

.PHONY: up
up: ## Bring the whole stack up (detached); the backend auto-applies migrations
	docker compose up --build -d
	@echo "waiting for postgres to become healthy..."
	@until [ "$$(docker inspect -f '{{.State.Health.Status}}' party-line-postgres-1 2>/dev/null)" = "healthy" ]; do \
		sleep 1; \
	done
	@# The backend container embeds the migrations and applies them at startup,
	@# so a plain `docker compose up` already boots a fully migrated, demo-seeded
	@# system. This external migrate step is now OPTIONAL and kept only as a
	@# belt-and-suspenders no-op (golang-migrate reports "no change" once the
	@# backend has already migrated). Remove it freely; `docker compose up` alone
	@# is sufficient on a fresh checkout.
	$(MAKE) migrate.up
	@echo "app: http://localhost:5173   (same app also on http://localhost:8080)"

.PHONY: up-lan
up-lan: ## Bring the stack up for calls from another computer on the LAN (scripts/dev-up.sh)
	./scripts/dev-up.sh

.PHONY: down
down: ## Stop the whole stack (keeps volumes)
	docker compose down

.PHONY: logs
logs: ## Tail logs from all services
	docker compose logs -f
