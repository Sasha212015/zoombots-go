FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download || true
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /zoombots .

FROM debian:bookworm-slim
LABEL org.opencontainers.image.source="https://github.com/Sasha212015/zoombots-go"
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates ffmpeg xvfb x11vnc \
    fonts-liberation libasound2 libatk-bridge2.0-0 libatk1.0-0 libcups2 \
    libdbus-1-3 libdrm2 libgbm1 libgtk-3-0 libnspr4 libnss3 libx11-xcb1 \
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
