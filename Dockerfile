# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gmail-cleaner ./cmd/gmail-cleaner

FROM alpine:3.21

RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 appuser \
    && mkdir -p /app/data \
    && chown -R appuser:appuser /app

WORKDIR /app

ENV WEB_AUTH=true
ENV BIND_HOST=0.0.0.0

COPY --from=builder /out/gmail-cleaner /usr/local/bin/gmail-cleaner

USER appuser

EXPOSE 8766 8767

ENTRYPOINT ["/usr/local/bin/gmail-cleaner"]
