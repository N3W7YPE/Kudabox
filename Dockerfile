FROM golang:1.27.5-alpine AS build

WORKDIR /src
ENV GOFLAGS=-mod=vendor \
    GOPROXY=off \
    GOSUMDB=off \
    GOTOOLCHAIN=local \
    CGO_ENABLED=0
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -ldflags="-s -w" -o /out/kudabox ./cmd/kudabox

FROM alpine:3.22

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 kudabox \
    && adduser -S -D -H -u 10001 -G kudabox kudabox

WORKDIR /app
COPY --from=build /out/kudabox /app/kudabox
COPY config.yaml /app/config.yaml
RUN mkdir -p /app/data/photos && chown -R kudabox:kudabox /app

USER kudabox
ENV LISTEN_ADDR=:8080 \
    PHOTO_DIR=/app/data/photos
EXPOSE 8080

ENTRYPOINT ["/app/kudabox"]
