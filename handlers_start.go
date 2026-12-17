package main

import (
	"context"
	"encoding/json"
	"fmt"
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

	manual := r.FormValue("manual") == "1" || r.FormValue("manual") == "true" || r.FormValue("manual") == "on"

	var gs []BotGroup
	if r.FormValue("single") == "1" || manual {
		mode := strings.TrimSpace(r.FormValue("mode"))
		count, err := strconv.Atoi(strings.TrimSpace(r.FormValue("count")))
		if err != nil || count < 1 {
			http.Error(w, "invalid count", 400)
			return
		}
		if manual {
			count = 1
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
	if !manual {
		for _, g := range gs {
			if g.FakeNames {
				needFake = true
				break
			}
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
	if manual {
		setStatus("Manual test: 1 browser open — enter name & join via VNC")
		fmt.Println("[start] MANUAL TEST mode — 1 bot, no auto name/join")
	} else {
		setStatus(fmt.Sprintf("Running %d bots in %d groups...", total, len(ready)))
		fmt.Println("[start] launching", total, "bots")
	}

	go func() {
		var wg sync.WaitGroup
		slot := 0
		for _, rg := range ready {
			for i := 0; i < rg.g.Count; i++ {
				wg.Add(1)
				slot++
				workerID := slot
				cam, wav, prefix, fake := rg.cam, rg.wav, rg.prefix, rg.g.FakeNames
				go func() {
					defer wg.Done()
					delay := time.Duration(workerID-1) * 400 * time.Millisecond
					if delay > 0 {
						timer := time.NewTimer(delay)
						select {
						case <-ctx.Done():
							timer.Stop()
							return
						case <-timer.C:
						}
					} else {
						select {
						case <-ctx.Done():
							return
						default:
						}
					}
					worker(ctx, workerID, zoomURL, cam, wav, prefix, fake, manual)
				}()
			}
		}
		wg.Wait()
		running.Store(false)
		setStatus("Stopped")
	}()

	fmt.Fprint(w, "ok")
}
