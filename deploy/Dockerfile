# claudam-control image (linux/arm64 and linux/amd64). It carries the agent
# binaries (linux/amd64) that claudam-control registers and signs at startup
# (03 §5); build them first with `make agent`.
# The Go version is the one go.mod names; the official image sets
# GOTOOLCHAIN=local, so it must not be older.
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X claudam/internal/version.Version=${VERSION}" -o /out/claudam-control ./cmd/claudam-control

FROM alpine:3.22
RUN adduser -D -H -u 10001 claudam && apk add --no-cache ca-certificates tzdata postgresql17-client
ARG VERSION=dev
COPY --from=build /out/claudam-control /usr/local/bin/claudam-control
# Agent binaries: bin/linux-amd64/claudam-agent becomes /opt/claudam/agents/<version>/claudam-agent.
COPY bin/linux-amd64/claudam-agent /opt/claudam/agents/${VERSION}/claudam-agent
USER claudam
EXPOSE 7080
ENTRYPOINT ["/usr/local/bin/claudam-control"]
