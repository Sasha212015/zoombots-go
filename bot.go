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
		Set("disable-background-networking", "true").
		Set("disable-background-timer-throttling", "true").
		Set("disable-backgrounding-occluded-windows", "true").
		Set("disable-breakpad", "true").
		Set("disable-component-extensions-with-background-pages", "true").
		Set("disable-features", "IsolateOrigins,site-per-process,TranslateUI,BlinkGenPropertyTrees").
		Set("disable-hang-monitor", "true").
		Set("disable-ipc-flooding-protection", "true").
		Set("disable-renderer-backgrounding", "true").
		Set("enable-features", "NetworkService,NetworkServiceInProcess").
		Set("force-color-profile", "srgb").
		Set("metrics-recording-only", "true").
		Set("mute-audio", "false").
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

		window.chrome = {
			runtime: {
				OnInstalledReason: { CHROME_UPDATE: 'chrome_update', INSTALL: 'install', SHARED_MODULE_UPDATE: 'shared_module_update', UPDATE: 'update' },
				OnRestartReason: { APP_UPDATE: 'app_update', OS_UPDATE: 'os_update', PERIODIC: 'periodic' },
				PlatformArch: { ARM: 'arm', ARM64: 'arm64', MIPS: 'mips', MIPS64: 'mips64', X86_32: 'x86-32', X86_64: 'x86-64' },
				PlatformNaclArch: { ARM: 'arm', MIPS: 'mips', MIPS64: 'mips64', X86_32: 'x86-32', X86_64: 'x86-64' },
				PlatformOs: { ANDROID: 'android', CROS: 'cros', LINUX: 'linux', MAC: 'mac', OPENBSD: 'openbsd', WIN: 'win' },
				RequestUpdateCheckStatus: { NO_UPDATE: 'no_update', THROTTLED: 'throttled', UPDATE_AVAILABLE: 'update_available' }
			},
			app: { isInstalled: false, InstallState: { DISABLED: 'disabled', INSTALLED: 'installed', NOT_INSTALLED: 'not_installed' }, RunningState: { CANNOT_RUN: 'cannot_run', READY_TO_RUN: 'ready_to_run', RUNNING: 'running' } },
			csi: function() {},
			loadTimes: function() {}
		};

		const langs = [locale, locale.split('-')[0], 'en-US', 'en'].filter((v, i, a) => a.indexOf(v) === i);
		Object.defineProperty(navigator, 'languages', { get: () => langs });
		Object.defineProperty(navigator, 'language', { get: () => locale });

		Object.defineProperty(navigator, 'plugins', {
			get: () => {
				const arr = [
					{ name: 'Chrome PDF Plugin', filename: 'internal-pdf-viewer', description: 'Portable Document Format' },
					{ name: 'Chrome PDF Viewer', filename: 'mhjfbmdgcfjbbpaeojofohoefgiehjai', description: '' },
					{ name: 'Native Client', filename: 'internal-nacl-plugin', description: '' }
				];
				arr.item = (i) => arr[i] || null;
				arr.namedItem = (n) => arr.find(p => p.name === n) || null;
				arr.refresh = () => {};
				Object.setPrototypeOf(arr, PluginArray.prototype);
				return arr;
			}
		});

		const isWin = navigator.userAgent.includes('Windows');
		Object.defineProperty(navigator, 'platform', { get: () => isWin ? 'Win32' : 'Linux x86_64' });
		Object.defineProperty(navigator, 'hardwareConcurrency', { get: () => [4, 6, 8, 12, 16][Math.floor(Math.random()*5)] });
		Object.defineProperty(navigator, 'deviceMemory', { get: () => [4, 8, 16][Math.floor(Math.random()*3)] });
		Object.defineProperty(navigator, 'maxTouchPoints', { get: () => 0 });

		const origQuery = window.navigator.permissions.query;
		window.navigator.permissions.query = (parameters) => (
			parameters.name === 'notifications' ?
				Promise.resolve({ state: Notification.permission }) :
				origQuery(parameters)
		);

		const getParameterProxyHandler = {
			apply: function(target, ctx, args) {
				const param = args[0];
				const result = Reflect.apply(target, ctx, args);
				if (param === 37445) return 'Intel Inc.';
				if (param === 37446) return 'Intel Iris OpenGL Engine';
				return result;
			}
		};
		try {
			const addProxy = (obj, prop) => {
				const proto = Object.getPrototypeOf(obj);
				if (proto && proto[prop]) {
					Object.defineProperty(proto, prop, {
						value: new Proxy(proto[prop], getParameterProxyHandler)
					});
				}
			};
			const canvas = document.createElement('canvas');
			const gl = canvas.getContext('webgl') || canvas.getContext('experimental-webgl');
			if (gl) addProxy(gl, 'getParameter');
			const gl2 = canvas.getContext('webgl2');
			if (gl2) addProxy(gl2, 'getParameter');
		} catch (e) {}

		const toDataURL = HTMLCanvasElement.prototype.toDataURL;
		HTMLCanvasElement.prototype.toDataURL = function() {
			const ctx = this.getContext('2d');
			if (ctx) {
				const shift = { r: Math.floor(Math.random()*10)-5, g: Math.floor(Math.random()*10)-5, b: Math.floor(Math.random()*10)-5, a: Math.floor(Math.random()*10)-5 };
				const w = this.width, h = this.height;
				if (w > 0 && h > 0 && w < 500 && h < 500) {
					const imageData = ctx.getImageData(0, 0, Math.min(w,16), Math.min(h,16));
					for (let i = 0; i < imageData.data.length; i += 4) {
						imageData.data[i+0] = imageData.data[i+0] + shift.r;
						imageData.data[i+1] = imageData.data[i+1] + shift.g;
						imageData.data[i+2] = imageData.data[i+2] + shift.b;
						imageData.data[i+3] = imageData.data[i+3] + shift.a;
					}
					ctx.putImageData(imageData, 0, 0);
				}
			}
			return toDataURL.apply(this, arguments);
		};

		try {
			const origGetChannelData = AudioBuffer.prototype.getChannelData;
			AudioBuffer.prototype.getChannelData = function() {
				const results = origGetChannelData.apply(this, arguments);
				for (let i = 0; i < results.length; i += 100) {
					results[i] = results[i] + Math.random() * 0.0001;
				}
				return results;
			};
		} catch (e) {}

		try {
			if (navigator.mediaDevices && navigator.mediaDevices.enumerateDevices) {
				const origEnum = navigator.mediaDevices.enumerateDevices.bind(navigator.mediaDevices);
				navigator.mediaDevices.enumerateDevices = async () => {
					const devices = await origEnum();
					if (devices && devices.length > 0) return devices;
					return [
						{ deviceId: 'default', kind: 'audioinput', label: 'Default - Microphone', groupId: 'group1' },
						{ deviceId: 'default', kind: 'audiooutput', label: 'Default - Speaker', groupId: 'group1' },
						{ deviceId: 'default', kind: 'videoinput', label: 'Integrated Camera', groupId: 'group2' }
					];
				};
			}
		} catch (e) {}

		try {
			Object.defineProperty(navigator, 'connection', {
				get: () => ({
					effectiveType: '4g',
					rtt: 50 + Math.floor(Math.random()*50),
					downlink: 8 + Math.random()*4,
					saveData: false
				})
			});
		} catch (e) {}
	}`, locale)

	_ = proto.EmulationSetTimezoneOverride{TimezoneID: tz}.Call(page)
	_ = proto.EmulationSetUserAgentOverride{
		UserAgent: ua,
		AcceptLanguage: locale,
		Platform: func() string {
			if strings.Contains(ua, "Windows") {
				return "Windows"
			}
			if strings.Contains(ua, "Macintosh") {
				return "macOS"
			}
			return "Linux"
		}(),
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
