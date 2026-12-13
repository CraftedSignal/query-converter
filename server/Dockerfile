# Build with the query-converter repository root as the context. Builder and
# runtime are immutable and directly discoverable by Dependabot.
ARG BUILDPLATFORM=linux/amd64
FROM --platform=${BUILDPLATFORM} golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ENV GOFLAGS="-p=2"
WORKDIR /src
COPY engine/ ./engine/
COPY server/ ./server/
WORKDIR /src/server
RUN GOWORK=off CGO_ENABLED=0 go test ./... && GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /collector .

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /collector /collector
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/collector"]
