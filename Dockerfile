# Images are pinned by tag and digest; Renovate keeps them up to date.
FROM node:26.13.0-alpine@sha256:c6ad9e9c1d80f6eb607c26b4b0a132ff7a2344fad1c78ea3baa2a7d4c8de6d94 AS web
WORKDIR /web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS api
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
ENTRYPOINT ["/debridge"]
