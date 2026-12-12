# syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine AS builder

WORKDIR /src

RUN apk add --no-cache ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/trecta-server ./cmd/trecta-server

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/trecta-server /usr/local/bin/trecta-server

EXPOSE 443/tcp 443/udp 8443/tcp 8388/tcp 9091/tcp

USER nonroot:nonroot

ENTRYPOINT ["/usr/local/bin/trecta-server"]
CMD ["serve", "--config", "/etc/trecta/trecta-server.yaml"]
