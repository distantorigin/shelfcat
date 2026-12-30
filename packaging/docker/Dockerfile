# Makes the ready-made image, from the programs that go run ./build release puts
# in dist/image. Keep it the same as the last part of the main Dockerfile.
FROM alpine:3
ARG TARGETARCH
RUN apk add --no-cache tzdata && adduser -D -u 1000 shelfcat && install -d -o shelfcat -g shelfcat /data
COPY --chmod=755 shelfcat-${TARGETARCH} /usr/local/bin/shelfcat
COPY ["LICENSE.txt", "Third-party licenses.txt", "/usr/share/licenses/shelfcat/"]
USER shelfcat
# SHELFCAT_SERVICE leaves starting and stopping to Docker.
ENV SHELFCAT_DIR=/data SHELFCAT_LISTEN=0.0.0.0 SHELFCAT_SERVICE=1
VOLUME /data
EXPOSE 13390 13391
HEALTHCHECK --start-period=60s CMD wget -q -O /dev/null http://127.0.0.1:13390/login
ENTRYPOINT ["shelfcat"]
CMD ["up"]
