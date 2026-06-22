# Pure-Go build (no cgo) -> static binary -> scratch. tzf embeds its timezone
# data and modernc sqlite is pure Go, so no OS files or certs are needed.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /geocoder .

FROM scratch
COPY --from=build /geocoder /geocoder
EXPOSE 9008
ENTRYPOINT ["/geocoder"]
CMD ["serve", "-addr", ":9008", "-index", "/data/geocoder.sqlite"]
