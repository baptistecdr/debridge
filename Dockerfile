# Images are pinned by tag and digest; Renovate keeps them up to date.
FROM node:26.13.0-alpine@sha256:8996bb5821d62a8fd9bb27c1cb07462f3fdce6e47d640c6a881ead0b064ce216 AS web
WORKDIR /web
COPY web/package*.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27.3-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18 AS api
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
