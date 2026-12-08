# BuildKit provides TARGETOS/TARGETARCH for each requested output platform.
FROM cgr.dev/chainguard/go:latest AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /server .

# Chainguard static publishes amd64 and arm64 variants; Buildx selects the
# matching runtime image for each platform in the OCI index.
FROM cgr.dev/chainguard/static:latest
COPY --from=builder /server /server

ENTRYPOINT ["/server"]
EXPOSE 8080
