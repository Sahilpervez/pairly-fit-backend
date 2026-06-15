.PHONY: build run migrate swagger test lint docker-build docker-up docker-down gen-supabase-jwt-key supabase-tpa

build:
	go build -o bin/api ./cmd/api
	go build -o bin/migrate ./cmd/migrate

run:
	go run ./cmd/api

migrate-up:
	go run ./cmd/migrate up

migrate-down:
	go run ./cmd/migrate down

swagger:
	swag init -g cmd/api/main.go -o docs/ --parseDependency --parseInternal

test:
	go test ./... -v -race

lint:
	golangci-lint run ./...

docker-build:
	docker build -t pairly-fit-backend:latest .

docker-up:
	docker compose up --build

docker-down:
	docker compose down -v

gen-supabase-jwt-key:
	@bash scripts/gen-supabase-jwt-key.sh $(if $(F),-f,)

# Manage Supabase Third-Party Auth issuers. Examples:
#   make supabase-tpa ARGS=list
#   make supabase-tpa ARGS="sync https://new-host.example.com"
supabase-tpa:
	@bash scripts/supabase-tpa.sh $(ARGS)
