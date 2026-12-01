# zoombots-go

Zoom web-client bots (Go + rod) with web UI, modes, Docker (Xvfb headed Chrome).

## Quick start

```bash
git clone git@github.com:Sasha212015/zoombots-go.git
cd zoombots-go
# put secret.key (64 hex chars), optional names.txt, modes/<name>/{name.txt,video.mp4 or pic.png+audio.mp3}
docker compose up -d --build
# open http://127.0.0.1:8765
```

## Update

```bash
cd zoombots-go
git pull
docker compose up -d --build
```

## Modes layoutn
```
modes/MyMode/
  name.txt
  video.mp4          # preferred
  # or pic.png + audio.mp3
```

## Files

- `main.go` — app
- `web/index.html` — UI (single / multi groups)
- `docker-compose.yml`, `Dockerfile`, `entrypoint.sh`
- `names.txt` — optional fake names list
- `secret.key` — AES key for zoomp.pp.ua links (not in git)
