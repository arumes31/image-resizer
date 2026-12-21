# Build stage
FROM golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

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
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

WORKDIR /app

# Install fonts for text overlay and ca-certificates for HTTPS
RUN apk add --no-cache ttf-dejavu ca-certificates 'libcrypto3>=3.5.9-r1' 'libssl3>=3.5.9-r1' 'zlib>=1.4-r0' \
    'busybox>=1.37.0-r35' 'busybox-binsh>=1.37.0-r35' 'ssl_client>=1.37.0-r35'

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
