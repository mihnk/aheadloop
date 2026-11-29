# syntax=docker/dockerfile:1
# Aheadloop container image: one binary, three roles (server,
# worker, the trusted kube-pod helper). Reproducible: pinned base images,
# the locked frontend dependencies, -trimpath, no build ID, SOURCE_DATE_EPOCH.
# Runtime: scratch, non-root (65532), no shell, no credentials. Third-party
# notices: /licenses/ in the image and `aheadloop licenses`.
#
# Release images: scripts/release-image.sh (docs/releasing.md) sets VERSION,
# RELEASE, REVISION, TREE_STATE and SOURCE_DATE_EPOCH from the checkout; a
# plain `docker build .` is a development build with no commit recorded.
ARG GO_IMAGE=golang:1.27@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666
ARG NODE_IMAGE=node:22-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS ui
WORKDIR /src/frontend
ENV CI=true COREPACK_ENABLE_DOWNLOAD_PROMPT=0
COPY frontend/package.json frontend/pnpm-lock.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile
COPY frontend/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS TARGETARCH VERSION=0.1.0-dev RELEASE="" REVISION="" TREE_STATE=""
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
COPY --from=ui /src/frontend/dist ./internal/webui/dist
RUN printf '%s\n' 'Built web UI (embedded by go:embed).' > internal/webui/dist/README.txt && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
      -ldflags "-s -w -buildid= -X main.version=${VERSION} -X main.release=${RELEASE} -X main.commit=${REVISION} -X main.treeState=${TREE_STATE}" \
      -o /out/aheadloop ./cmd/aheadloop && \
    mkdir -p /out/rootfs/etc /out/rootfs/tmp /out/rootfs/home/aheadloop /out/rootfs/licenses/aheadloop /out/rootfs/licenses/go /out/rootfs/licenses/web-console && \
    cp cmd/aheadloop/notices/aheadloop-LICENSE /out/rootfs/licenses/aheadloop/LICENSE && \
    cp cmd/aheadloop/notices/go-LICENSE /out/rootfs/licenses/go/LICENSE && \
    cp internal/webui/dist/THIRD_PARTY_NOTICES.txt /out/rootfs/licenses/web-console/THIRD_PARTY_NOTICES.txt && \
    printf 'aheadloop:x:65532:65532:aheadloop:/home/aheadloop:/sbin/nologin\n' > /out/rootfs/etc/passwd && \
    printf 'aheadloop:x:65532:\n' > /out/rootfs/etc/group

FROM scratch
ARG VERSION=0.1.0-dev REVISION="" CREATED=""
LABEL org.opencontainers.image.title="Aheadloop" \
      org.opencontainers.image.description="Continuous verification for coding agents: server, worker and Kubernetes executor" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.created="${CREATED}" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.url="https://aheadloop.mihnk.org"
COPY --from=build --chown=65532:65532 /out/rootfs/ /
COPY --from=build /out/aheadloop /aheadloop
USER 65532:65532
ENV HOME=/home/aheadloop
ENTRYPOINT ["/aheadloop"]
CMD ["--help"]
