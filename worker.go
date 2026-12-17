package main

import (
	"context"
	"math/rand"
	"time"
)

func acquireID() int {
	idMu.Lock()
	defer idMu.Unlock()
	for {
		id := nextID
		nextID++
		bannedMu.Lock()
		bad := banned[id]
		bannedMu.Unlock()
		if !bad {
			return id
		}
	}
}

func banID(id int) {
	bannedMu.Lock()
	banned[id] = true
	bannedMu.Unlock()
}

func worker(ctx context.Context, workerID int, url, cam, wav, prefix string, fake bool) {
	blockCount := 0
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		id := acquireID()
		result := runBot(ctx, id, url, cam, wav, prefix, fake)
		switch result {
		case "ended", "stopped":
			return
		case "kicked", "bot_blocked":
			banID(id)
			blockCount++
			// Экспоненциальный backoff: 3s → 6s → 12s → … до ~45–70s
			base := 3000 << min(blockCount-1, 4) // 3,6,12,24,48 сек
			jitter := rand.Intn(base/2 + 1500)
			delay := time.Duration(base+jitter) * time.Millisecond
			if delay > 70*time.Second {
				delay = 70 * time.Second
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		default:
			// Обычная ошибка (timeout и т.п.) — короткий ретрай
			blockCount = 0
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(2500+rand.Intn(2000)) * time.Millisecond):
			}
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
