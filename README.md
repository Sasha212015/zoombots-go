# zoombots-go

Zoom bots (Go + rod). **Modes are baked into the Docker image** at build time (`COPY modes`).

## Git: modes not in repo

`modes/` is gitignored (large mp4). Keep modes only on the build machine.

```bash
git rm -r --cached modes 2>/dev/null || true
git add .gitignore && git commit -m "ignore modes" && git push
```

## Build image (with modes inside)

```bash
cp build.sh.example build.sh
# put GITHUB_TOKEN in build.sh or export it
chmod +x build.sh
# ensure ./modes/<Mode>/{name.txt,video.mp4|pic+mp3} exists
./build.sh
```

Compose does **not** mount over `/app/modes`.

```bash
docker compose up -d
# UI http://127.0.0.1:8765
```

## Source files

`main.go` `handlers.go` `worker.go` `media.go` `nav.go` `bot.go` `ui_actions.go`
