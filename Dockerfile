FROM --platform=$BUILDPLATFORM golang:1.27 AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=development
WORKDIR /src
COPY go.mod *.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /pushgateway-cleaner .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /pushgateway-cleaner /pushgateway-cleaner
ENTRYPOINT ["/pushgateway-cleaner"]
