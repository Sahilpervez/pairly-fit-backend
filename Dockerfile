# ---- build stage ----
FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

# ---- runtime stage ----
FROM alpine:3.21
RUN apk add --no-cache ca-certificates && adduser -D -u 1001 appuser
COPY --from=build /out/api /api
COPY --from=build /out/migrate /migrate
COPY --from=build /src/migrations /migrations
EXPOSE 8080
USER appuser
ENTRYPOINT ["/api"]
