# syntax=docker/dockerfile:1

# Stage 1: compile. It always runs on the machine of the build (BUILDPLATFORM)
# and cross-compiles for the target (TARGETARCH): no slow emulation to build the
# arm64 image on an amd64 runner.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/monedb ./cmd/monedb \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/monesql ./cmd/monesql \
 && mkdir /out/data

# Stage 2: the image that runs. Only the two static binaries: no shell, no
# package manager, and it runs as a user that is not root (uid 65532).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/monedb /out/monesql /usr/local/bin/
COPY --from=build --chown=65532:65532 /out/data /var/lib/monedb

# See cmd/monedb: every flag has an environment variable.
ENV MONEDB_ADDR=0.0.0.0:5433 \
    MONEDB_DATA_DIR=/var/lib/monedb \
    MONEDB_HEALTH_ADDR=0.0.0.0:8080

# 5433: the database. 8080: /healthz and /readyz.
EXPOSE 5433 8080
ENTRYPOINT ["/usr/local/bin/monedb"]
