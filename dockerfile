# Build stage
FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder

WORKDIR /app

# Install build dependencies
RUN apk add --no-cache gcc musl-dev

# Copy module files
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build the application
RUN CGO_ENABLED=1 go build -ldflags="-s -w" -o image-resizer ./cmd/server/main.go

# Final stage
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

WORKDIR /app

# Install fonts for text overlay and ca-certificates for HTTPS
RUN apk add --no-cache ttf-dejavu ca-certificates 'libcrypto3>=3.5.9-r1' 'libssl3>=3.5.9-r1' 'zlib>=1.4-r0' \
    'busybox>=1.38.0-r13' 'busybox-binsh>=1.38.0-r13' 'ssl_client>=1.38.0-r13'

# Copy binary from builder
COPY --from=builder /app/image-resizer .

# BUG-16 FIX: Copy both web/ and static/ directories into the image.
# Previously, only web/ was copied, but the app also needs static/
# for uploads and processed file storage.
COPY --from=builder /app/web ./web
COPY --from=builder /app/static ./static

# Run as an unprivileged user; only the runtime data directories are writable.
RUN addgroup -S app && adduser -S -G app -H -h /app app && \
    mkdir -p static/uploads static/processed && \
    chown app:app static/uploads static/processed && \
    chmod 750 static/uploads static/processed

EXPOSE 5000

ENV PORT=5000 \
    ENV=production

USER app

CMD ["./image-resizer"]
