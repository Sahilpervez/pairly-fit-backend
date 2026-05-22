.PHONY: build run migrate swagger test lint docker-build docker-up docker-down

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
