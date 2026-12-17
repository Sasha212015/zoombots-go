# zoomer-protocol branch

Вместо браузера (go-rod) боты заходят по **протоколу Zoom Meeting SDK WebSocket** — как официальный Web SDK.

Это обходит captcha и «Automated bots are not allowed», потому что join идёт не через обычный web client, а через SDK API.

Основа: [RealKeyboardWarrior/zoomer](https://github.com/RealKeyboardWarrior/zoomer) (форк [chris124567/zoomer](https://github.com/chris124567/zoomer)).

## Что нужно

1. **Zoom Meeting SDK app** (не JWT старого типа):
   - [marketplace.zoom.us/develop/create](https://marketplace.zoom.us/develop/create)
   - Create → **Meeting SDK** → не публиковать
   - App Credentials → **Client ID** = `ZOOM_API_KEY`, **Client Secret** = `ZOOM_API_SECRET`

2. Переменные окружения для локального запуска:

```
ZOOM_API_KEY=...
ZOOM_API_SECRET=...
```

Для Docker Compose добавь эти переменные в `.env` рядом с compose-файлом: Compose передаст их контейнеру.

3. Ссылка на встречу с `pwd=` (или meeting number + password).

## Ограничения

- **Риск бана Zoom-аккаунта**, на котором создан Meeting SDK app (ToS / reverse engineering). Не используй основной аккаунт.
- На этой ветке бот **присутствует** в митинге (roster, chat API, mute indicators). Реальная камера/микрофон из `modes/` пока не подключены — для видео/аудио нужен `zoom/media` + FFmpeg/libopus (см. examples `send-video` / `send-audio` в zoomer).
- Без SDK credentials `/start` вернёт ошибку.

## Запуск

```bash
git checkout zoomer-protocol
go mod tidy
export ZOOM_API_KEY=...
export ZOOM_API_SECRET=...
go run .
# UI: http://localhost:8765
```

UI тот же: URL + число ботов + START. Каждый бот — отдельный WebSocket session с уникальным HWID и именем.
