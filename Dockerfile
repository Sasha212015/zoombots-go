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
    ca-certificates ffmpeg xvfb x11vnc \
    fonts-liberation libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libcups2t64 \
    libdbus-1-3 libdrm2 libgbm1 libgtk-3-0t64 libnspr4 libnss3 libx11-xcb1 \
    libxcomposite1 libxdamage1 libxrandr2 xdg-utils \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /zoombots /app/zoombots
COPY entrypoint.sh /app/entrypoint.sh
COPY web /app/web
# baked into image at build time (no runtime mounts)
COPY modes /app/modes
COPY secret.key /app/secret.key
COPY names.txt /app/names.txt
RUN chmod +x /app/entrypoint.sh && mkdir -p /app/cache /app/debug
ENV DISPLAY=:99
EXPOSE 8765 5900
ENTRYPOINT ["/app/entrypoint.sh"]
