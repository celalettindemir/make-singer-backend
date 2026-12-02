# Build stage
FROM golang:1.25-alpine AS builder

WORKDIR /app

# Install dependencies
RUN apk add --no-cache git

# Copy go mod files
COPY go.mod go.sum* ./
RUN go mod download

# Copy source code
COPY . .

# Build
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o main ./cmd/server
# One-time deploy-window tool of the native 16 rename (run as a k8s Job with
# the same image: /app/rename-migrate <subcommand>).
RUN CGO_ENABLED=0 GOOS=linux go build -o rename-migrate ./cmd/rename-migrate

# Final stage
FROM alpine:3.19

WORKDIR /app

# Install ca-certificates for HTTPS and curl for healthcheck
RUN apk --no-cache add ca-certificates curl

# Copy binary from builder
COPY --from=builder /app/main .
COPY --from=builder /app/rename-migrate .
COPY --from=builder /app/config.yaml .

# Expose port
EXPOSE 8000

# Run
CMD ["./main"]
