# mailsync: a static Go binary on a pinned Alpine (a shell for `docker exec`); arm64 and amd64.
ARG GO_IMAGE=docker.io/library/golang:1.27-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa
ARG RUN_IMAGE=docker.io/library/alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

FROM ${GO_IMAGE} AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
RUN go test ./... \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /mailsync ./cmd/mailsync \
 && /mailsync version

FROM ${RUN_IMAGE}
ARG VERSION=dev
RUN adduser -D -H -u 8145 -h /data -s /sbin/nologin mailsync
COPY --from=build /mailsync /usr/local/bin/mailsync
LABEL org.opencontainers.image.title="mailsync" \
      org.opencontainers.image.description="Two-way IMAP sync of a provider's mailbox (Proton via Bridge) with a home server, by the provider's message IDs." \
      org.opencontainers.image.version="${VERSION}"
# /data: state.json, journal.jsonl (a volume, writable by 8145); the config at /config/mailsync.json.
USER 8145:8145
VOLUME /data
ENTRYPOINT ["/usr/local/bin/mailsync"]
CMD ["run"]
