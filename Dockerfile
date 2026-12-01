FROM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY app/embed.go ./app/embed.go
COPY app/sql/ ./app/sql/
COPY app/static/ ./app/static/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/agent-console ./cmd/console

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /out/agent-console /usr/local/bin/agent-console
USER 65534:65534
ENV CONSOLE_LISTEN=127.0.0.1:4520
CMD ["/usr/local/bin/agent-console"]
