# Build GoClaw as a small static binary.
FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /goclaw ./cmd/goclaw

# Minimal runtime image for Render Free.
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata     && adduser -D -h /home/goclaw goclaw
WORKDIR /home/goclaw
COPY --from=builder /goclaw /usr/local/bin/goclaw
COPY render-start.sh /usr/local/bin/render-start.sh
RUN chmod 755 /usr/local/bin/render-start.sh     && mkdir -p /home/goclaw/.goclaw     && chown -R goclaw:goclaw /home/goclaw
USER goclaw
ENV HOME=/home/goclaw
EXPOSE 10000
ENTRYPOINT ["/usr/local/bin/render-start.sh"]
