# syntax=docker/dockerfile:1

# --- Stage 1: Build static pure-Go forge binary ---
FROM golang:1.26-bookworm AS go-builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=0.1
ARG COMMIT=unknown
ARG BUILD_TIME=unknown
RUN CGO_ENABLED=0 go build \
    -trimpath \
    -ldflags="-s -w -X github.com/waywalkerxp/forgego/internal/version.Release=${VERSION} -X github.com/waywalkerxp/forgego/internal/version.Commit=${COMMIT} -X github.com/waywalkerxp/forgego/internal/version.BuildTime=${BUILD_TIME}" \
    -o /out/forge ./cmd/forge

# --- Stage 2: Build FFmpeg + ffprobe with libfdk_aac enabled ---
FROM debian:bookworm-slim AS ffmpeg-builder

ARG FFMPEG_VERSION=7.1.1
ENV DEBIAN_FRONTEND=noninteractive

RUN sed -i 's/Components: main/Components: main non-free/' /etc/apt/sources.list.d/debian.sources && \
    apt-get update && apt-get install -y --no-install-recommends \
        build-essential \
        ca-certificates \
        curl \
        libfdk-aac-dev \
        libmp3lame-dev \
        libopus-dev \
        libvorbis-dev \
        nasm \
        pkg-config \
        xz-utils && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /tmp/ffmpeg-src
RUN curl -fsSL "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz" | tar -xJ --strip-components=1 && \
    ./configure \
        --prefix=/usr/local \
        --enable-gpl \
        --enable-nonfree \
        --enable-libfdk-aac \
        --enable-libmp3lame \
        --enable-libvorbis \
        --enable-libopus \
        --disable-debug \
        --disable-doc \
        --disable-ffplay \
        --disable-network \
        --disable-autodetect \
        --enable-zlib && \
    make -j"$(nproc)" && \
    make install

# --- Stage 3: Minimal runtime image ---
FROM debian:bookworm-slim AS runtime

ENV DEBIAN_FRONTEND=noninteractive

RUN sed -i 's/Components: main/Components: main non-free/' /etc/apt/sources.list.d/debian.sources && \
    apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates \
        curl \
        libfdk-aac2 \
        libmp3lame0 \
        libopus0 \
        libvorbis0a \
        libvorbisenc2 \
        tzdata \
        zlib1g && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd -g 1000 forge && \
    useradd -u 1000 -g 1000 -m -s /usr/sbin/nologin forge && \
    mkdir -p /data/incoming /data/output /data/archive /data/library /data/state /data/forge-keys /config && \
    chown -R forge:forge /data /config

COPY --from=go-builder /out/forge /usr/local/bin/forge
COPY --from=ffmpeg-builder /usr/local/bin/ffmpeg /usr/local/bin/ffmpeg
COPY --from=ffmpeg-builder /usr/local/bin/ffprobe /usr/local/bin/ffprobe

USER forge
WORKDIR /data

ENV FORGE_PATHS_INCOMING_DIR=/data/incoming \
    FORGE_PATHS_OUTPUT_DIR=/data/output \
    FORGE_PATHS_ARCHIVE_DIR=/data/archive \
    FORGE_PATHS_LIBRARY_DIR=/data/library \
    FORGE_PATHS_STATE_DIR=/data/state \
    FORGE_SERVER_HOST=0.0.0.0 \
    FORGE_SERVER_PORT=8484

EXPOSE 8484

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD curl -fsS http://127.0.0.1:8484/api/health || exit 1

ENTRYPOINT ["/usr/local/bin/forge"]
CMD ["serve"]
