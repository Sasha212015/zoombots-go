FROM debian:sid AS build
WORKDIR /src
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates golang-go build-essential pkg-config libopus-dev \
    libavcodec-dev libavformat-dev libavutil-dev libavdevice-dev \
    libavfilter-dev libswscale-dev libswresample-dev \
    && rm -rf /var/lib/apt/lists/*
COPY . .
RUN go mod tidy
RUN CGO_ENABLED=1 go build -tags nolibopusfile -o /zoombots .

FROM debian:sid-slim
LABEL org.opencontainers.image.source="https://github.com/Sasha212015/zoombots-go"
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates ffmpeg \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /zoombots /app/zoombots
COPY web /app/web
# baked into image at build time (no runtime mounts)
COPY modes /app/modes
COPY secret.key /app/secret.key
COPY names.txt /app/names.txt
RUN mkdir -p /app/cache /app/debug
EXPOSE 8765
CMD ["/app/zoombots"]
