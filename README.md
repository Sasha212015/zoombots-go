# zoombots-go

Zoom web-client bots (Go + rod) with web UI, modes, Docker (Xvfb headed Chrome).

**Repo:** https://github.com/Sasha212015/zoombots-go

## Clone (первый раз)

```bash
git clone git@github.com:Sasha212015/zoombots-go.git
# или HTTPS:
# git clone https://github.com/Sasha212015/zoombots-go.git
cd zoombots-go
```

Если репозиторий **private** — нужен SSH-ключ в GitHub или Personal Access Token:

```bash
git clone https://<TOKEN>@github.com/Sasha212015/zoombots-go.git
```

## Подготовка

```bash
# ключ AES (64 hex-символа) для zoomp.pp.ua — локально, не в git
echo 'YOUR_64_HEX_CHARS_HERE' > secret.key

# опционально фейковые имена
cp names.txt.example names.txt

# режим
mkdir -p modes/Demo
echo 'Demo' > modes/Demo/name.txt
# положить video.mp4 ИЛИ pic.png + audio.mp3 в modes/Demo/
```

## Сборка и запуск

```bash
# если main.go — заглушка: собрать из частей
sh assemble.sh   # склеивает main.go.part0..2 → main.go

docker compose up -d --build
# UI: http://127.0.0.1:8765
```

## Обновление (pull)

```bash
cd zoombots-go
git pull
sh assemble.sh   # если изменились part-файлы
docker compose up -d --build
```

## Структура

| Файл | Назначение |
|------|------------|
| `main.go` / `main.go.part*` | Код приложения |
| `assemble.sh` | Склеивает part* → main.go |
| `web/index.html` | Веб-UI |
| `docker-compose.yml` | Сервис :8765, volumes |
| `Dockerfile` | build + Xvfb + ffmpeg |
| `modes/` | Режимы ботов |
| `names.txt` | Фейковые имена |
| `secret.key` | AES ключ (не коммитить) |

## Режимы

```
modes/MyMode/
  name.txt
  video.mp4           # предпочтительно
  # или pic.png + audio.mp3
```

Медиа: первые ~10 кадров видео в цикле, аудио отдельно до 120с.
