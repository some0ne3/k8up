FROM docker.io/library/alpine:3.24 as restic

RUN apk add --update --no-cache \
    bash \
    ca-certificates \
    curl

COPY go.mod fetch_restic.sh ./
RUN ./fetch_restic.sh /usr/local/bin/restic \
    && /usr/local/bin/restic version

# Build k8up in-image (cross-compiled on the build host) so a single
# `docker buildx build --platform linux/amd64,linux/arm64` produces a correct
# binary per arch, instead of copying whatever prebuilt ./k8up is in the context.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26-alpine as build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /out/k8up ./cmd/k8up

FROM rclone/rclone:latest as rclone
FROM docker.io/library/alpine:3.24 as k8up

ENTRYPOINT ["k8up"]

RUN mkdir /.cache && chmod -R g=u /.cache

RUN apk add --update --no-cache \
    bash \
    ca-certificates \
    curl \
    fuse \
    openssh-client \
    tzdata \
    kubectl \
    jq

ENV RESTIC_BINARY=/usr/local/bin/restic

COPY --from=restic /usr/local/bin/restic $RESTIC_BINARY
COPY --from=rclone /usr/local/bin/rclone /usr/local/bin/rclone
COPY --from=build /out/k8up /usr/local/bin/

RUN chmod a+x /usr/local/bin/k8up
RUN $RESTIC_BINARY version

USER 65532
