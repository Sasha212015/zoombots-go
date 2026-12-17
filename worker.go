package main

import (
	"context"
	"fmt"
	"math/rand"
	"sync"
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

// workerSequential запускает одного бота и ждёт, пока он войдёт в конференцию
// (или окончательно упадёт). После успешного входа бот продолжает жить в фоне.
// Возвращает true, если бот успешно вошёл.
func workerSequential(ctx context.Context, url, cam, wav, prefix string, fake bool, alive *sync.WaitGroup) bool {
	blockCount := 0
	for {
		select {
		case <-ctx.Done():
			return false
		default:
		}

		id := acquireID()
		joined := make(chan struct{}, 1)
		done := make(chan string, 1)

		alive.Add(1)
		go func(botID int) {
			defer alive.Done()
			res := runBot(ctx, botID, url, cam, wav, prefix, fake, func() {
				select {
				case joined <- struct{}{}:
				default:
				}
			})
			select {
			case done <- res:
			default:
			}
		}(id)

		select {
		case <-ctx.Done():
			return false
		case <-joined:
			fmt.Println("[seq] bot", id, "joined, next can start")
			return true
		case result := <-done:
			switch result {
			case "ended", "stopped":
				return false
			case "kicked", "bot_blocked":
				banID(id)
				blockCount++
				base := 5000 << min(blockCount-1, 3) // 5,10,20,40 сек
				jitter := rand.Intn(base/3 + 2000)
				delay := time.Duration(base+jitter) * time.Millisecond
				if delay > 90*time.Second {
					delay = 90 * time.Second
				}
				fmt.Println("[seq] bot", id, "blocked/kicked, backoff", delay)
				select {
				case <-ctx.Done():
					return false
				case <-time.After(delay):
				}
			default:
				blockCount = 0
				fmt.Println("[seq] bot", id, "error, short retry")
				select {
				case <-ctx.Done():
					return false
				case <-time.After(time.Duration(3000+rand.Intn(2500)) * time.Millisecond):
				}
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
