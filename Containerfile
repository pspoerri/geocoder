# Pure-Go build (no cgo) -> static binary -> scratch. tzf embeds its timezone
# data and modernc sqlite is pure Go, so no OS files or certs are needed.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# VERSION is the release tag (or commit) the workflow passes in; /version
# and the debug page show it.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags="-s -w -X main.version=${VERSION}" -o /geocoder ./src

FROM scratch
COPY --from=build /geocoder /geocoder
EXPOSE 9008
ENTRYPOINT ["/geocoder"]
# The -vN suffix is the index compatibility version: bump it when a release
# needs a rebuilt index. Upload /data/geocoder-vN.sqlite first, then tag the
# release; the rollout switches binary and index together.
CMD ["serve", "-addr", ":9008", "-index", "/data/geocoder-v3.sqlite", "-boundaries", "/data/boundaries-v1.sqlite"]
