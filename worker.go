package main

import (
	"context"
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
			done <- res
		}(id)

		select {
		case <-ctx.Done():
			return false
		case <-joined:
			// Успешно в конференции — можно запускать следующего
			fmtPrintln("[seq] bot", id, "joined, next can start")
			return true
		case result := <-done:
			// Упал до входа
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
				fmtPrintln("[seq] bot", id, "blocked/kicked, backoff", delay)
				select {
				case <-ctx.Done():
					return false
				case <-time.After(delay):
				}
			default:
				blockCount = 0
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

// маленький хелпер чтобы не тащить fmt в каждый файл зря
func fmtPrintln(a ...interface{}) {
	println(sprintArgs(a...)...)
}

func sprintArgs(a ...interface{}) []interface{} {
	return a
}
