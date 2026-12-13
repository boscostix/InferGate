FROM golang:1.27.1-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
RUN CGO_ENABLED=0 go build -trimpath -o /mock-provider ./cmd/mock-provider
RUN CGO_ENABLED=0 go build -trimpath -o /gateway ./cmd/gateway

FROM alpine:3.23
WORKDIR /app
COPY --from=build /gateway ./gateway
COPY --from=build /mock-provider ./mock-provider
COPY configs/*.example.yaml ./configs/
ENV INFERGATE_SERVER_HOST=0.0.0.0
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/gateway"]
