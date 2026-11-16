# Images are pinned by tag and digest; Renovate keeps them up to date.
FROM node:26.13.1-alpine@sha256:6bd9ab43c0ec0190ca7b2d193906cb8b7edf6e7f4afa43ddeccd6452710bffb5 AS web
WORKDIR /web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27.4-alpine@sha256:0a5f7fe796599ff487605987432e7619ae45beeb2fba4c2ce0b907879932aebf AS api
WORKDIR /src
COPY api/go.mod api/go.sum ./
RUN go mod download
COPY api/ ./
COPY --from=web /web/dist ./internal/web/dist
# Set by CI's release job from web/package.json. Declared here, so that only this layer changes.
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /debridge ./cmd/debridge
# Created here so it can be copied with the right owner: the distroless
# nonroot user (65532) could not write to a root-owned volume.
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=api /debridge /debridge
COPY --from=api --chown=65532:65532 /data /data
ENV DEBRIDGE_DB_PATH=/data/debridge.db
VOLUME /data
EXPOSE 8080
# Distroless has no shell or curl: the binary probes its own GET /healthz.
HEALTHCHECK --interval=1m --timeout=10s --start-period=1m --retries=3 CMD ["/debridge", "healthcheck"]
ENTRYPOINT ["/debridge"]
