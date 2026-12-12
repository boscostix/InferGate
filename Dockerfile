FROM golang:1.27.1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /gateway ./cmd/gateway

FROM alpine:3.23
WORKDIR /app
COPY --from=build /gateway ./gateway
COPY configs/gateway.example.yaml ./configs/
ENV INFERGATE_SERVER_HOST=0.0.0.0
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/gateway"]
