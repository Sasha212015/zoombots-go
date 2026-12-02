# zoombots-go

Zoom web bots (Go + rod), web UI, Docker/Xvfb. Modes and media stay **local** (not in git).

Repo: https://github.com/Sasha212015/zoombots-go

## Clone / pull

```bash
git clone git@github.com:Sasha212015/zoombots-go.git
cd zoombots-go
# later:
git pull
```

## Remove modes from git (if already committed)

```bash
git rm -r --cached modes
echo 'modes/' >> .gitignore
git add .gitignore
git commit -m "stop tracking modes"
git push
# optional: purge history of large mp4 — git filter-repo / BFG
```

## Local setup

```bash
echo 'YOUR_64_HEX_SECRET' > secret.key
cp names.txt.example names.txt   # optional
mkdir -p modes/Demo
echo Demo > modes/Demo/name.txt
# add video.mp4 or pic.png+audio.mp3 under modes/Demo/
```

## Run (compose, modes volume)

```bash
docker compose up -d --build
# http://127.0.0.1:8765
```

## Build & push image to GHCR

```bash
export GITHUB_USER=Sasha212015
export GITHUB_TOKEN=ghp_xxx   # scope: write:packages, read:packages
chmod +x build.sh
./build.sh
# or: ./build.sh v1.0.0
```

Image: `ghcr.io/sasha212015/zoombots-go:latest`

On another machine:

```bash
echo $GITHUB_TOKEN | docker login ghcr.io -u Sasha212015 --password-stdin
docker pull ghcr.io/sasha212015/zoombots-go:latest
# still need local modes/, secret.key, names.txt + compose volumes
docker compose up -d
```

## Source layout (package main)

| File | Role |
|------|------|
| `main.go` | entry, state, HTTP routes |
| `handlers.go` | web API, modes, groups, start/stop |
| `worker.go` | ID pool, rejoin loop |
| `media.go` | ffmpeg y4m/wav |
| `nav.go` | Zoom URL, permissions, form checks |
| `bot.go` | browser session / join |
| `ui_actions.go` | name, unmute, video, clicks |
| `build.sh` | docker build + ghcr push |

Modes are **not** in the image; mounted at runtime.
