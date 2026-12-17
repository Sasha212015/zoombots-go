package main

import (
	"context"
	"fmt"
	"math/rand"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/proto"
	"github.com/go-rod/stealth"
)

// Только Linux UA — контейнер реально на Linux; Windows/Mac UA на Linux = красный флаг.
var linuxUserAgents = []string{
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/139.0.0.0 Safari/537.36",
}

func runBot(ctx context.Context, id int, rawURL, cam, wav, prefix string, fake bool, manual bool) string {
	select {
	case <-ctx.Done():
		return "stopped"
	default:
	}

	if err := waitFileReady(cam, 512, 3*time.Second); err != nil {
		return "error"
	}
	if err := waitFileReady(wav, 256, 3*time.Second); err != nil {
		return "error"
	}

	w := []int{1280, 1366, 1440, 1536, 1600, 1920}[rand.Intn(6)]
	h := []int{720, 768, 800, 864, 900, 1080}[rand.Intn(6)]
	ua := linuxUserAgents[rand.Intn(len(linuxUserAgents))]
	locale := locales[rand.Intn(len(locales))]
	tz := timezones[rand.Intn(len(timezones))]

	l := launcher.New().
		Headless(false).
		Set("use-fake-ui-for-media-stream", "true").
		Set("use-fake-device-for-media-stream", "true").
		Set("use-file-for-fake-video-capture", cam).
		Set("use-file-for-fake-audio-capture", wav).
		Set("autoplay-policy", "no-user-gesture-required").
		Set("disable-blink-features", "AutomationControlled").
		Set("no-first-run", "").
		Set("no-default-browser-check", "").
		Set("disable-dev-shm-usage", "true").
		Set("window-size", fmt.Sprintf("%d,%d", w, h)).
		Set("lang", locale).
		Set("user-agent", ua).
		Delete("enable-automation")

	controlURL, err := l.Launch()
	if err != nil {
		fmt.Println("[bot]", id, "launch error:", err)
		return "error"
	}

	browser := rod.New().ControlURL(controlURL).MustConnect()
	defer browser.MustClose()

	page := stealth.MustPage(browser)
	defer page.MustClose()

	select {
	case <-ctx.Done():
		return "stopped"
	default:
	}

	grantMedia(page, "https://app.zoom.us")
	grantMedia(page, "https://zoom.us")

	// Расширенный stealth для обхода детекции Zoom (даже в manual-режиме).
	// Согласованные значения под Linux + Chrome UA.
	hc := []int{4, 6, 8, 12, 16}[rand.Intn(5)]
	dm := []int{4, 8, 16}[rand.Intn(3)]
	page.MustEval(`(locale, hc, dm) => {
		try {
			Object.defineProperty(navigator, 'webdriver', { get: () => undefined });
		} catch (e) {}
		try {
			const langs = [locale, locale.split('-')[0], 'en-US', 'en'].filter((v, i, a) => a.indexOf(v) === i);
			Object.defineProperty(navigator, 'languages', { get: () => langs });
			Object.defineProperty(navigator, 'language', { get: () => locale });
		} catch (e) {}
		try {
			Object.defineProperty(navigator, 'hardwareConcurrency', { get: () => hc });
			Object.defineProperty(navigator, 'deviceMemory', { get: () => dm });
			Object.defineProperty(navigator, 'platform', { get: () => 'Linux x86_64' });
			Object.defineProperty(navigator, 'vendor', { get: () => 'Google Inc.' });
			Object.defineProperty(navigator, 'appVersion', { get: () => navigator.userAgent.split(') ')[1] || '' });
		} catch (e) {}
		try {
			const originalGetParameter = WebGLRenderingContext.prototype.getParameter;
			WebGLRenderingContext.prototype.getParameter = function(parameter) {
				if (parameter === 37445) return 'Intel Open Source Technology Center'; // VENDOR
				if (parameter === 37446) return 'Mesa DRI Intel(R) UHD Graphics (CML GT2)'; // RENDERER
				return originalGetParameter.apply(this, arguments);
			};
		} catch (e) {}
	}`, locale, hc, dm)

	_ = proto.EmulationSetTimezoneOverride{TimezoneID: tz}.Call(page)
	_ = proto.EmulationSetUserAgentOverride{
		UserAgent:      ua,
		AcceptLanguage: locale,
		Platform:       "Linux",
	}.Call(page)

	u := wcURL(rawURL)
	if err := page.Navigate(u); err != nil {
		return "error"
	}
	grantMedia(page, u)
	grantMedia(page, "https://app.zoom.us")

	humanDelay(400, 900)
	microMove(page)
	humanDelay(100, 250)
	microMove(page)
	if !waitForJoinForm(ctx, page, 5*time.Minute) && !isJoiningOrInMeeting(page) {
		saveDebug(page, id, "join-form-timeout")
		return "error"
	}

	select {
	case <-ctx.Done():
		return "stopped"
	default:
	}

	// --- MANUAL TEST: только spoof + форма, без авто-имени/Join ---
	if manual {
		fmt.Println("[bot]", id, "MANUAL: form ready — enter name & join via VNC")
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return "stopped"
			case <-ticker.C:
				text := pageText(page)
				low := strings.ToLower(text)
				if strings.Contains(low, "automated bots") || strings.Contains(low, "ботам не разрешено") ||
					strings.Contains(low, "ботам запрещено") || botBlockRe.MatchString(text) || captchaRe.MatchString(text) {
					saveDebug(page, id, "bot-blocked")
					fmt.Println("[bot]", id, "MANUAL: blocked by Zoom")
					return "bot_blocked"
				}
				if kickedRe.MatchString(text) {
					saveDebug(page, id, "kicked")
					return "kicked"
				}
				if endedRe.MatchString(text) {
					return "ended"
				}
			}
		}
	}

	name := nextDisplayName(id, prefix, fake)
	if !setNameReliable(ctx, page, name) {
		if stillOnJoinForm(page) || !isJoiningOrInMeeting(page) {
			saveDebug(page, id, "name-fail")
			return "error"
		}
	}
	humanDelay(200, 450)

	if isAccountLoginWall(page) {
		saveDebug(page, id, "login-wall")
		return "bot_blocked"
	}

	if el, err := firstNameInput(page); err == nil && el != nil {
		_ = el.Click(proto.InputMouseButtonLeft, 1)
		humanDelay(80, 160)
		page.KeyActions().Press(input.Enter).MustDo()
		humanDelay(600, 1100)
	} else {
		page.KeyActions().Press(input.Enter).MustDo()
		humanDelay(600, 1100)
	}

	if isAccountLoginWall(page) {
		saveDebug(page, id, "login-wall")
		return "bot_blocked"
	}

	if stillOnJoinForm(page) {
		joined := false
		for i := 0; i < 4; i++ {
			select {
			case <-ctx.Done():
				return "stopped"
			default:
			}
			if isAccountLoginWall(page) {
				saveDebug(page, id, "login-wall")
				return "bot_blocked"
			}
			if clickJoinHuman(page) {
				joined = true
				break
			}
			page.KeyActions().Press(input.Enter).MustDo()
			humanDelay(450, 850)
		}
		if !joined {
			if isAccountLoginWall(page) {
				saveDebug(page, id, "login-wall")
				return "bot_blocked"
			}
			if !isJoiningOrInMeeting(page) {
				saveDebug(page, id, "no-join")
				return "error"
			}
		}
	}

	if isAccountLoginWall(page) {
		saveDebug(page, id, "login-wall")
		return "bot_blocked"
	}

	joinAt := time.Now()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return "stopped"
		default:
		}
		ensureAudioAndMic(page)
		ensureVideo(page)
		camOff, _ := page.Eval(`() => {
			const isStart = (s) => {
				s = (s || '').toLowerCase();
				if (!s) return false;
				if (s.includes('stop video') || s.includes('выключить видео')) return false;
				return s.includes('start video') || s.includes('start my video') ||
					s.includes('включить видео') || s.includes('увімкнути відео');
			};
			for (const el of document.querySelectorAll('button, [role="button"], [aria-label]')) {
				const aria = el.getAttribute('aria-label') || '';
				const text = el.innerText || '';
				if (isStart(aria) || isStart(text)) return true;
			}
			return false;
		}`)
		micOff, _ := page.Eval(`() => {
			const check = (s) => {
				s = (s || '').toLowerCase();
				return s.includes('unmute') || s.includes('включить микрофон') || s.includes('включить звук');
			};
			for (const el of document.querySelectorAll('button, [role="button"], [aria-label]')) {
				const aria = el.getAttribute('aria-label') || '';
				const text = el.innerText || '';
				if (check(aria) || check(text)) return true;
			}
			return false;
		}`)
		if camOff != nil && micOff != nil && !camOff.Value.Bool() && !micOff.Value.Bool() && time.Since(joinAt) > 1200*time.Millisecond {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	lastMediaCheck := time.Now()

	for {
		select {
		case <-ctx.Done():
			return "stopped"
		case <-ticker.C:
			text := pageText(page)
			low := strings.ToLower(text)
			connecting := strings.Contains(low, "connecting") || strings.Contains(low, "загруз") ||
				strings.Contains(low, "loading") || strings.Contains(low, "please wait") ||
				strings.Contains(low, "подожд") || strings.Contains(low, "joining") || strings.Contains(low, "подключ")

			if strings.Contains(low, "automated bots") || strings.Contains(low, "ботам не разрешено") ||
				strings.Contains(low, "ботам запрещено") || isAccountLoginWall(page) {
				saveDebug(page, id, "bot-blocked")
				return "bot_blocked"
			}
			if time.Since(joinAt) < 15*time.Second || time.Since(lastMediaCheck) > 2*time.Second {
				ensureAudioAndMic(page)
				ensureVideo(page)
				lastMediaCheck = time.Now()
			}
			if time.Since(joinAt) < 15*time.Second || connecting {
				continue
			}
			if botBlockRe.MatchString(text) || captchaRe.MatchString(text) {
				saveDebug(page, id, "bot-blocked")
				return "bot_blocked"
			}
			if kickedRe.MatchString(text) {
				saveDebug(page, id, "kicked")
				return "kicked"
			}
			if endedRe.MatchString(text) {
				return "ended"
			}
		}
	}
}
