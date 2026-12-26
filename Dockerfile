# syntax=docker/dockerfile:1
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/flags . \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/flags /flags
COPY --from=build --chown=65532:65532 /out/data /data
ENV KEPT_DATA=/data
USER nonroot:nonroot
EXPOSE 8083
VOLUME ["/data"]
ENTRYPOINT ["/flags"]
