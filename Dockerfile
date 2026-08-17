# syntax=docker/dockerfile:1

# Build stage: Go 1.26 toolchain (pinned, never "latest").
FROM golang:1.26 AS builder
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
# TARGETOS/TARGETARCH are supplied by buildx so amd64 and arm64 images build natively.
ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/arcticcargoserver ./cmd/arcticcargoserver

# Runtime stage: minimal image carrying only the server binary.
FROM alpine:3.20 AS runtime
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
RUN mkdir -p /data
COPY --from=builder /out/arcticcargoserver /app/arcticcargoserver
EXPOSE 51551
ENV ARCTIC_STATE=/data/state.json
ENTRYPOINT ["/app/arcticcargoserver"]
