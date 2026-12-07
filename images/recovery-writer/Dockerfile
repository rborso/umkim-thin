# Small, single-purpose image for the recovery writer. It contains the console
# binary (for recovery-writer) and the LLDAP password helper, so the writer can
# mutate a password without a kubectl bridge or the cluster's admin credential.
#
# Build context is the repository root.
FROM golang:1.24-alpine@sha256:8bee1901f1e530bfb4a7850aa7a479d17ae3a18beb6e09064ed54cfd245b7191 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/umkim-thin ./cmd/umkim-thin

FROM ghcr.io/lldap/lldap@sha256:2a8454b668c1aba7157e832eab0e242e1e7eb5fb7591d7e7774ba05286511ca8 AS lldap

FROM alpine:3.24.3@sha256:be2656061b536c1883c4034790e21d0a09c5aaaf51968b89368a3c0371ea2c9a
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H -u 65532 -s /sbin/nologin app
COPY --from=build /out/umkim-thin /usr/local/bin/umkim-thin
COPY --from=lldap /app/lldap_set_password /usr/local/bin/lldap_set_password
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/umkim-thin"]
