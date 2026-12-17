package main

import (
	"context"
	"fmt"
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
	// cam/wav/manual ignored on zoomer-protocol branch
	_ = cam
	_ = wav
	_ = manual

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		id := acquireID()
		fmt.Println("[worker]", workerID, "slot", id)
		result := runBotZoomer(ctx, id, url, prefix, fake)
		switch result {
		case "ended", "stopped":
			return
		case "kicked", "bot_blocked":
			banID(id)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(1500+rand.Intn(2000)) * time.Millisecond):
			}
		default:
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(2000+rand.Intn(1500)) * time.Millisecond):
			}
		}
	}
}
