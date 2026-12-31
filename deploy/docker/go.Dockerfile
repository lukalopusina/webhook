# syntax=docker/dockerfile:1
# One image holds every Go command; Compose services pick one with `command:`.

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY platform ./platform
COPY services ./services
COPY tools ./tools
COPY migrations ./migrations
# One binary per main package, named after its directory (services/commerce-api -> commerce-api).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./services/... ./tools/...

FROM alpine:3.22
# /data is owned by the app user so named volumes mounted there are writable.
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 app && \
    mkdir /data && chown app:app /data
COPY --from=build /out/ /usr/local/bin/
USER app
