# Build GoClaw and its local Cortex dependency.
FROM golang:1.26-alpine AS builder
RUN apk add --no-cache git
WORKDIR /src

# GoClaw's go.mod replaces github.com/sausheong/cortex with ../cortex.
# Fetch that sibling repository so the local replacement exists in Docker.
RUN git clone --depth 1 https://github.com/sausheong/cortex.git /cortex

COPY go.mod go.sum ./
RUN go mod download
COPY . .

# Reconcile module metadata with the complete source tree before compiling.
RUN go mod tidy
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /goclaw ./cmd/goclaw

# Minimal runtime image for Render Free.
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -h /home/goclaw goclaw
WORKDIR /home/goclaw
COPY --from=builder /goclaw /usr/local/bin/goclaw
COPY render-start.sh /usr/local/bin/render-start.sh
RUN chmod 755 /usr/local/bin/render-start.sh \
    && mkdir -p /home/goclaw/.goclaw \
    && chown -R goclaw:goclaw /home/goclaw
USER goclaw
ENV HOME=/home/goclaw
EXPOSE 10000
ENTRYPOINT ["/usr/local/bin/render-start.sh"]
