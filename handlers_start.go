package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

func handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if running.Load() {
		http.Error(w, "already running", 400)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	rawURL := strings.TrimSpace(r.FormValue("url"))
	if rawURL == "" {
		http.Error(w, "invalid url", 400)
		return
	}

	var gs []BotGroup
	if r.FormValue("single") == "1" {
		mode := strings.TrimSpace(r.FormValue("mode"))
		count, err := strconv.Atoi(strings.TrimSpace(r.FormValue("count")))
		if err != nil || count < 1 {
			http.Error(w, "invalid count", 400)
			return
		}
		if mode == "" || !modeValid(mode) {
			http.Error(w, "invalid mode", 400)
			return
		}
		fake := r.FormValue("fake_names") == "1" || r.FormValue("fake_names") == "true" || r.FormValue("fake_names") == "on"
		gs = []BotGroup{{ID: 0, Mode: mode, Count: count, FakeNames: fake}}
	} else {
		groupsMu.Lock()
		gs = append([]BotGroup(nil), groups...)
		groupsMu.Unlock()
		if len(gs) == 0 {
			http.Error(w, "no groups — add at least one", 400)
			return
		}
	}

	needFake := false
	for _, g := range gs {
		if g.FakeNames {
			needFake = true
			break
		}
	}
	if needFake {
		loadNamesFile("names.txt")
		namesMu.Lock()
		empty := len(namesList) == 0
		namesMu.Unlock()
		if empty {
			http.Error(w, "names.txt empty or missing", 400)
			return
		}
		shuffleNames()
	}

	zoomURL, err := resolveZoomURL(rawURL)
	if err != nil {
		http.Error(w, "url: "+err.Error(), 400)
		return
	}
	if !strings.Contains(strings.ToLower(zoomURL), "zoom") {
		http.Error(w, "invalid url", 400)
		return
	}

	force := r.FormValue("force") == "1" || r.FormValue("force") == "true"
	modeNames := make([]string, 0, len(gs))
	for _, g := range gs {
		modeNames = append(modeNames, g.Mode)
	}
	if ok, bad := modesY4MReady(modeNames); !ok && !force {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(409)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"error":   "y4m_not_ready",
			"modes":   bad,
			"message": "y4m ещё не готов для: " + strings.Join(bad, ", "),
		})
		return
	}

	setStatus("Preparing media...")

	type readyGroup struct {
		g      BotGroup
		cam    string
		wav    string
		prefix string
	}
	var ready []readyGroup
	for _, g := range gs {
		if !modeValid(g.Mode) {
			http.Error(w, "invalid mode in group: "+g.Mode, 400)
			setStatus("Ready")
			return
		}
		setStatus("Preparing media: " + g.Mode)
		fmt.Println("[start] prepare", g.Mode)
		cam, wav, err := prepareMedia(g.Mode, force)
		if err != nil {
			http.Error(w, "media ["+g.Mode+"]: "+err.Error(), 500)
			setStatus("Ready")
			return
		}
		ready = append(ready, readyGroup{
			g:      g,
			cam:    cam,
			wav:    wav,
			prefix: modeNamePrefix(g.Mode),
		})
	}
	time.Sleep(200 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	cancelFn = cancel
	running.Store(true)

	total := 0
	for _, rg := range ready {
		total += rg.g.Count
	}
	setStatus(fmt.Sprintf("Running %d bots (sequential join)...", total))
	fmt.Println("[start] sequential launch of", total, "bots")

	go func() {
		var alive sync.WaitGroup
		defer func() {
			alive.Wait()
			running.Store(false)
			setStatus("Stopped")
		}()

		slot := 0
		for _, rg := range ready {
			for i := 0; i < rg.g.Count; i++ {
				select {
				case <-ctx.Done():
					return
				default:
				}
				slot++
				cam, wav, prefix, fake := rg.cam, rg.wav, rg.prefix, rg.g.FakeNames

				fmt.Println("[seq] starting bot slot", slot, "/", total)
				setStatus(fmt.Sprintf("Joining bot %d/%d...", slot, total))

				ok := workerSequential(ctx, zoomURL, cam, wav, prefix, fake, &alive)
				if !ok {
					select {
					case <-ctx.Done():
						return
					default:
						fmt.Println("[seq] slot", slot, "failed permanently, skip")
						continue
					}
				}

				// Пауза перед следующим ботом — только если ещё есть кого запускать
				if slot < total {
					// 6–14 сек между успешными входами
					pause := time.Duration(6000+rand.Intn(8000)) * time.Millisecond
					fmt.Println("[seq] pause", pause, "before next bot")
					setStatus(fmt.Sprintf("Joined %d/%d, waiting before next...", slot, total))
					select {
					case <-ctx.Done():
						return
					case <-time.After(pause):
					}
				}
			}
		}

		setStatus(fmt.Sprintf("Running %d bots (all joined or finished)...", total))
		fmt.Println("[seq] all slots processed, waiting for bots to finish")
		// Ждём пока все живые боты не завершатся (ended/stopped/ctx cancel)
		alive.Wait()
	}()

	fmt.Fprint(w, "ok")
}
