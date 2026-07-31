# =============================================================================
# Stage 1: Build the godb-server binary
# =============================================================================
FROM golang:1.24-alpine AS builder

RUN apk add --no-cache git ca-certificates

WORKDIR /src

# Cache module downloads in a separate layer
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Build a statically linked binary
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/godb-server ./cmd/server

# =============================================================================
# Stage 2: Minimal runtime image
# =============================================================================
FROM alpine:3.24

RUN apk add --no-cache ca-certificates tzdata

# Create a non-root user and group
RUN addgroup -S godb && adduser -S -G godb godb

WORKDIR /app

COPY --from=builder /out/godb-server .

# The binary listens on 27017 by default; override via GODB_PORT
EXPOSE 27017

# Switch to the non-root user
USER godb

ENTRYPOINT ["/app/godb-server"]