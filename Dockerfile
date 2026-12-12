# golang dockerfile
FROM golang:1.25 AS builder

# Set the Current Working Directory inside the container
WORKDIR /app

# Copy go mod and sum files
COPY go.mod go.sum ./

# Copy the source from the current directory to the Working Directory inside the container
COPY . .

# Update dependencies after copying source
RUN go mod tidy

# Build the Go app
RUN CGO_ENABLED=0 GOOS=linux go build -o main ./cmd/main.go

# Path: Dockerfile
# golang dockerfile
FROM gcr.io/distroless/static-debian10

EXPOSE 3000
# Set the Current Working Directory inside the container
WORKDIR /app

# Copy the Pre-built binary file from the previous stage
COPY --from=builder --chown=nonroot:nonroot /app/main .

ARG VERSION

ENV VERSION=$VERSION

USER nonroot

CMD ["./main", "serve"]

# Expose port 8080 to the outside world