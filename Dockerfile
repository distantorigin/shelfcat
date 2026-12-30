# Builds Shelfcat from this folder's source. The ready-made image comes from
# packaging/docker/Dockerfile. Keep the last part of both the same.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY src ./src
# The tags leave out the parts of Tailscale that Shelfcat doesn't use.
RUN tags="$(grep -v '^#' "$(go list -m -f '{{.Dir}}' github.com/tailscale/tailcat)/build-tags.txt" | tr -d '\r\n')" && \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -tags "$tags" -o /shelfcat ./src

FROM alpine:3
RUN apk add --no-cache tzdata && adduser -D -u 1000 shelfcat && install -d -o shelfcat -g shelfcat /data
COPY --from=build /shelfcat /usr/local/bin/shelfcat
USER shelfcat
# SHELFCAT_SERVICE leaves starting and stopping to Docker.
ENV SHELFCAT_DIR=/data SHELFCAT_LISTEN=0.0.0.0 SHELFCAT_SERVICE=1
VOLUME /data
EXPOSE 13390 13391
HEALTHCHECK --start-period=60s CMD wget -q -O /dev/null http://127.0.0.1:13390/login
ENTRYPOINT ["shelfcat"]
CMD ["up"]
