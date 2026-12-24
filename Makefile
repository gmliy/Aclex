.PHONY: help build test web-build up down logs migrate health clean

help:
	@echo "Aclex v0.2.0 Makefile"
	@echo "  make build     - Build all Go binaries (api, scheduler, recorder)"
	@echo "  make test      - Run Go and Python unit tests"
	@echo "  make web-build - Install, typecheck, and build web console"
	@echo "  make up        - Start full stack via Docker Compose"
	@echo "  make down      - Stop Docker Compose stack"
	@echo "  make logs      - Tail Docker Compose logs"
	@echo "  make migrate   - Apply PostgreSQL migrations"
	@echo "  make health    - Run health check script"
	@echo "  make clean     - Remove local build artifacts"

build:
	mkdir -p bin
	go build -o bin/aclex-api ./apps/api/cmd/api
	go build -o bin/aclex-scheduler ./apps/scheduler/cmd/scheduler
	go build -o bin/aclex-recorder ./apps/recorder/cmd/recorder

test:
	go test -v ./apps/...
	pytest -v tests/python

web-build:
	cd apps/web && npm ci && npm run typecheck && npm run build

up:
	./scripts/start.sh

down:
	./scripts/stop.sh

logs:
	docker compose logs -f --tail=100

# Credentials come from the postgres container's own environment; .env is
# never sourced as shell code. Migrations are idempotent and applied in order.
migrate:
	@set -e; \
	for migration in migrations/*.up.sql; do \
		echo "Applying $$migration"; \
		docker compose exec -T postgres \
			sh -c 'psql -v ON_ERROR_STOP=1 -U "$$POSTGRES_USER" -d "$$POSTGRES_DB"' \
			< "$$migration"; \
	done

health:
	./scripts/health-check.sh

clean:
	rm -rf bin apps/web/.next
