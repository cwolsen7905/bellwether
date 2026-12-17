# uBixBellwether: one static binary in a distroless image. The site it answers from and its
# config are not baked in: mount them (or build FROM this image and COPY them in).
#
#   docker run -p 8080:8080 -v ./dist:/site:ro -v ./bellwether:/etc/bellwether:ro \
#     -e LLM_URL=http://llama-swap:8080 -e LLM_MODEL=qwen3.8-27b ubixbellwether

# Cross-compiled (no cgo), so a multi-arch build needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /bellwether ./cmd/bellwether

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /bellwether /bellwether
ENV SITE_DIR=/site LISTEN=:8080 BELLWETHER_CONFIG=/etc/bellwether/bellwether.yaml
EXPOSE 8080
ENTRYPOINT ["/bellwether"]
