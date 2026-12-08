# syntax=docker/dockerfile:1
# tasks-api: backend de SpeedyTasks (Go, net/http, PostgreSQL).
# No hay go.sum en el repositorio: se genera con `go mod tidy` durante la construcción.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/tasks-api ./cmd/tasks-api

FROM alpine:3.20
RUN apk add --no-cache ca-certificates wget && adduser -D -H -u 10040 app
COPY --from=build /out/tasks-api /usr/local/bin/tasks-api
USER 10040
EXPOSE 8040
HEALTHCHECK --interval=30s --timeout=3s --start-period=20s --retries=3 \
  CMD wget -q -O /dev/null http://127.0.0.1:8040/health/ready || exit 1
ENTRYPOINT ["/usr/local/bin/tasks-api"]
