# Build with the query-converter repository root as the context. The pinned
# builder supplies the static executable and CA bundle; the runtime is scratch.
FROM --platform=${BUILDPLATFORM} golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ENV GOFLAGS="-p=2"
WORKDIR /src
COPY engine/ ./engine/
COPY server/ ./server/
WORKDIR /src/server
RUN test -s /etc/ssl/certs/ca-certificates.crt && GOWORK=off CGO_ENABLED=0 go test ./... && GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /collector .

FROM scratch
COPY --from=build --chmod=0555 /collector /collector
COPY --from=build --chmod=0444 /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV HOME=/nonexistent SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/collector"]
