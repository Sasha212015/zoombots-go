package main

import (
	"context"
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

	if _, _, ok := zoomSDKCreds(); !ok {
		http.Error(w, "set ZOOM_API_KEY and ZOOM_API_SECRET (Meeting SDK app credentials)", 400)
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
		if mode == "" {
			mode = "default"
		}
		// On zoomer path mode is mainly name prefix; validate only if folder exists
		if mode != "default" && !modeValid(mode) {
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
		for _, g := range gs {
			if g.Mode != "default" && !modeValid(g.Mode) {
				http.Error(w, "invalid mode in group: "+g.Mode, 400)
				return
			}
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

	// Media/y4m is browser-path only; zoomer joins without cam/wav.
	_ = r.FormValue("force")

	ctx, cancel := context.WithCancel(context.Background())
	cancelFn = cancel
	running.Store(true)

	total := 0
	for _, g := range gs {
		total += g.Count
	}
	if manual {
		setStatus("Manual / single: zoomer protocol (1 session)")
		fmt.Println("[start] MANUAL/single zoomer protocol")
	} else {
		setStatus(fmt.Sprintf("Zoomer protocol: %d bots in %d groups...", total, len(gs)))
		fmt.Println("[start] zoomer protocol, bots=", total, "groups=", len(gs))
	}

	go func() {
		var wg sync.WaitGroup
		slot := 0
		for _, g := range gs {
			mode := g.Mode
			if mode == "default" {
				scanModes()
				modesMu.RLock()
				if len(modesList) > 0 {
					mode = modesList[0]
				}
				modesMu.RUnlock()
			}
			prefix := mode
			if modeValid(mode) {
				prefix = modeNamePrefix(mode)
			}
			for i := 0; i < g.Count; i++ {
				wg.Add(1)
				slot++
				workerID := slot
				fake := g.FakeNames
				pfx := prefix
				go func() {
					defer wg.Done()
					delay := time.Duration(workerID-1) * 800 * time.Millisecond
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
					cam, wav, err := prepareMedia(mode, true)
					if err != nil {
						fmt.Println("[media]", mode, "prepare:", err)
						return
					}
					worker(ctx, workerID, zoomURL, cam, wav, pfx, fake, manual)
				}()
			}
		}
		wg.Wait()
		running.Store(false)
		setStatus("Stopped")
	}()

	fmt.Fprint(w, "ok")
}
