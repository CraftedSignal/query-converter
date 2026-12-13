# Build with the query-converter repository root as the context. Builder and
# runtime references must be supplied by digest by the private promotion job.
ARG GO_IMAGE
ARG RUNTIME_IMAGE
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY engine/ ./engine/
COPY server/ ./server/
WORKDIR /src/server
RUN GOWORK=off CGO_ENABLED=0 go test ./... && GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /collector .

FROM ${RUNTIME_IMAGE}
COPY --from=build /collector /collector
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/collector"]
