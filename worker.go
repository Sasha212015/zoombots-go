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

func worker(ctx context.Context, workerID int, url, cam, wav, prefix string, fake bool, manual bool) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		id := acquireID()
		result := runBot(ctx, id, url, cam, wav, prefix, fake, manual)
		switch result {
		case "ended", "stopped":
			return
		case "kicked", "bot_blocked":
			banID(id)
			if manual {
				// В ручном тесте не ретраим автоматически — один заход
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(800+rand.Intn(1200)) * time.Millisecond):
			}
		default:
			if manual {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(2000+rand.Intn(1500)) * time.Millisecond):
			}
		}
	}
}
