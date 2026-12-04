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

func runBot(ctx context.Context, id int, rawURL, cam, wav, prefix string, fake bool) string {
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

	w := []int{1280, 1366, 1440, 1536}[rand.Intn(4)]
	h := []int{720, 768, 800, 864, 900}[rand.Intn(5)]
	ua := userAgents[rand.Intn(len(userAgents))]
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
		Set("disable-infobars", "").
		Set("no-first-run", "").
		Set("no-default-browser-check", "").
		Set("disable-popup-blocking", "").
		Set("disable-notifications", "").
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

	page.MustEval(`(locale) => {
		Object.defineProperty(navigator, 'webdriver', { get: () => undefined });
		window.chrome = { runtime: {}, app: { isInstalled: false }, csi: function(){}, loadTimes: function(){} };
		Object.defineProperty(navigator, 'languages', { get: () => [locale, locale.split('-')[0], 'en-US', 'en'] });
		Object.defineProperty(navigator, 'plugins', {
			get: () => {
				const p = [
					{ name: 'Chrome PDF Plugin', filename: 'internal-pdf-viewer' },
					{ name: 'Chrome PDF Viewer', filename: 'mhjfbmdgcfjbbpaeojofohoefgiehjai' },
					{ name: 'Native Client', filename: 'internal-nacl-plugin' }
				];
				p.length = 3;
				return p;
			}
		});
		Object.defineProperty(navigator, 'platform', { get: () => (navigator.userAgent.includes('Windows') ? 'Win32' : 'Linux x86_64') });
		Object.defineProperty(navigator, 'hardwareConcurrency', { get: () => [4, 6, 8, 12, 16][Math.floor(Math.random()*5)] });
		Object.defineProperty(navigator, 'deviceMemory', { get: () => [4, 8, 16][Math.floor(Math.random()*3)] });
		Object.defineProperty(navigator, 'maxTouchPoints', { get: () => 0 });
	}`, locale)

	_ = proto.EmulationSetTimezoneOverride{TimezoneID: tz}.Call(page)

	u := wcURL(rawURL)
	if err := page.Navigate(u); err != nil {
		return "error"
	}
	grantMedia(page, u)
	grantMedia(page, "https://app.zoom.us")

	humanDelay(300, 600)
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

	name := nextDisplayName(id, prefix, fake)
	if !setNameReliable(ctx, page, name) {
		// Never submit the join form while a name input is still visible and
		// unverified, even if Zoom's page text says "connecting".
		if stillOnJoinForm(page) || !isJoiningOrInMeeting(page) {
			saveDebug(page, id, "name-fail")
			return "error"
		}
	}
	humanDelay(150, 300)

	if isAccountLoginWall(page) {
		saveDebug(page, id, "login-wall")
		return "bot_blocked"
	}

	if el, err := firstNameInput(page); err == nil && el != nil {
		_ = el.Click(proto.InputMouseButtonLeft, 1)
		humanDelay(50, 100)
		page.KeyActions().Press(input.Enter).MustDo()
		humanDelay(500, 900)
	} else {
		page.KeyActions().Press(input.Enter).MustDo()
		humanDelay(500, 900)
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
			humanDelay(400, 700)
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
