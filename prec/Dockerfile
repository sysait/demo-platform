FROM golang:1.27.4-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/prec ./cmd/prec

FROM alpine:20261128
RUN apk --no-cache add ca-certificates && adduser -D -u 1000 -g 1000 appuser
USER 1000:1000
WORKDIR /app
COPY --from=builder /out/prec /app/prec
EXPOSE 8080
ENTRYPOINT ["/app/prec", "serve", "--addr", ":8080"]
