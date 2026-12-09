.PHONY: dev verify test test-unit test-integration e2e db-up db-down migrate seed

DB_DSN ?= postgres://postgres:postgres@localhost:5432/kailopay?sslmode=disable&TimeZone=UTC
E2E_DSN ?= postgres://postgres:postgres@localhost:5432/kailopay_e2e?sslmode=disable&TimeZone=UTC

db-up:
	docker compose up -d postgres minio minio-init

db-down:
	docker compose down

migrate:
	DATABASE_DSN='$(DB_DSN)' go run ./cmd/migrate

seed:
	DATABASE_DSN='$(DB_DSN)' go run ./cmd/seed

dev: db-up
	DATABASE_DSN='$(DB_DSN)' go run ./cmd/migrate
	DATABASE_DSN='$(DB_DSN)' go run ./cmd/seed
	@echo "Starting API and worker (Ctrl-C to stop)..."
	@trap 'kill 0' INT TERM EXIT; \
		DATABASE_DSN='$(DB_DSN)' go run ./cmd/api & \
		DATABASE_DSN='$(DB_DSN)' go run ./cmd/worker & \
		wait

test: test-unit test-integration

test-unit:
	go vet ./...
	go test $$(go list ./... | grep -v '/internal/repository$$')

test-integration:
	TEST_DATABASE_DSN='$(E2E_DSN)' go test -race ./internal/repository/ -count=1

e2e:
	cd e2e && pnpm install --frozen-lockfile=false && API_BASE_URL=http://localhost:8080 DATABASE_DSN='$(E2E_DSN)' pnpm test:e2e

verify:
	go vet ./...
	go build ./...
	go test $$(go list ./... | grep -v '/internal/repository$$')
	TEST_DATABASE_DSN='$(E2E_DSN)' go test -race ./internal/repository/ -count=1
	cd ../kailo-sdk && pnpm install --frozen-lockfile=false && pnpm build && pnpm test
	cd e2e && pnpm install --frozen-lockfile=false && API_BASE_URL=http://localhost:8080 DATABASE_DSN='$(E2E_DSN)' pnpm test:e2e
