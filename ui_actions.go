package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"
)

func waitForJoinForm(ctx context.Context, page *rod.Page, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		// Zoom can render its consent prompt only after the initial shell. Keep
		// dismissing it while waiting instead of checking just once after nav.
		clickByText(page, []string{"Accept", "Принять", "Прийняти"}, 200*time.Millisecond)
		if stillOnJoinForm(page) {
			return true
		}
		time.Sleep(time.Second)
	}
	return stillOnJoinForm(page)
}

func firstNameInput(page *rod.Page) (*rod.Element, error) {
	res, err := page.Eval(`() => {
		const selectors = ["#input-for-name", "input[name='name']", "input[autocomplete='name']",
			"input[placeholder*='name' i]", "input[aria-label*='name' i]", "input[type='text']"];
		for (const selector of selectors) {
			for (const el of document.querySelectorAll(selector)) {
				const r = el.getBoundingClientRect(), s = getComputedStyle(el);
				if (r.width && r.height && s.display !== 'none' && s.visibility !== 'hidden') return selector;
			}
		}
		return '';
	}`)
	if err != nil || res == nil || res.Value.Str() == "" {
		return nil, fmt.Errorf("Zoom name input not found")
	}
	return page.Element(res.Value.Str())
}

func setNameReliable(ctx context.Context, page *rod.Page, name string) bool {
	for attempt := 0; attempt < 3; attempt++ {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		el, err := firstNameInput(page)
		if err == nil && el != nil {
			// Фокус + небольшая пауза как у человека
			_ = el.Click(proto.InputMouseButtonLeft, 1)
			humanDelay(180, 350)

			// Очистка: select all + backspace (не мгновенный clear)
			_ = el.SelectAllText()
			humanDelay(60, 140)
			page.KeyActions().Press(input.Backspace).MustDo()
			humanDelay(80, 180)

			// Посимвольный ввод с человеческими задержками
			if !typeHuman(ctx, el, name) {
				return false
			}

			humanDelay(220, 480)
			if readInputValue(el) == name {
				return true
			}

			// fallback только если посимвольный ввод не сработал
			_, _ = el.Eval(`(v) => {
				const input = this;
				input.focus();
				const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set;
				setter.call(input, '');
				input.dispatchEvent(new Event('input', { bubbles: true }));
				setter.call(input, v);
				input.dispatchEvent(new Event('input', { bubbles: true }));
				input.dispatchEvent(new Event('change', { bubbles: true }));
			}`, name)
			humanDelay(150, 300)
			if readInputValue(el) == name {
				return true
			}
		} else if isJoiningOrInMeeting(page) {
			return true
		}
		humanDelay(300, 600)
	}
	if _, err := firstNameInput(page); err != nil && isJoiningOrInMeeting(page) {
		return true
	}
	return false
}

// typeHuman печатает имя по одному символу с реалистичными паузами.
func typeHuman(ctx context.Context, el *rod.Element, name string) bool {
	runes := []rune(name)
	for i, r := range runes {
		select {
		case <-ctx.Done():
			return false
		default:
		}
		if err := el.Input(string(r)); err != nil {
			return false
		}
		// Базовая скорость печати ~80–160 ms на символ
		base := 70 + rand.Intn(90)
		// Иногда чуть дольше (пауза «подумал»)
		if rand.Intn(8) == 0 {
			base += 120 + rand.Intn(180)
		}
		// После пробела / дефиса чуть дольше
		if r == ' ' || r == '-' || r == '_' {
			base += 40 + rand.Intn(80)
		}
		// В середине имени редкая более длинная пауза
		if i > 2 && i < len(runes)-2 && rand.Intn(12) == 0 {
			base += 200 + rand.Intn(250)
		}
		humanDelay(base, base+40)
	}
	return true
}

func readInputValue(el *rod.Element) string {
	val, err := el.Eval(`() => (this.value || "").trim()`)
	if err != nil || val == nil {
		return ""
	}
	return val.Value.Str()
}

func isAccountLoginWall(page *rod.Page) bool {
	res, err := page.Eval(`() => {
		const body = (document.body && document.body.innerText || '').toLowerCase();
		if (body.includes('войти в аккаунт') || body.includes('sign in to join') ||
			body.includes('log in to join') || body.includes('sign in with') ||
			body.includes('automated bots') || body.includes('ботам не разрешено')) return true;
		let hasLogin = false, hasRealJoin = false;
		for (const b of document.querySelectorAll('button, [role="button"], a')) {
			const t = ((b.innerText||'') + ' ' + (b.getAttribute('aria-label')||'')).toLowerCase().trim();
			if (!t) continue;
			if (t.includes('войти в аккаунт') || t.includes('sign in') || t.includes('log in')) hasLogin = true;
			if ((t === 'join' || t === 'join meeting' || t === 'войти' || t.includes('присоединиться') || t.includes('приєднатися'))
				&& !t.includes('аккаунт') && !t.includes('account') && !t.includes('sign in')) hasRealJoin = true;
		}
		return hasLogin && !hasRealJoin;
	}`)
	return err == nil && res != nil && res.Value.Bool()
}

func clickJoinHuman(page *rod.Page) bool {
	res, err := page.Eval(`() => {
		const bad = (t) => {
			t = (t || '').toLowerCase();
			return t.includes('account') || t.includes('sign in') || t.includes('log in') ||
				t.includes('аккаунт') || t.includes('учётн') || t.includes('учетн') || t.includes('войти в аккаунт');
		};
		const isJoin = (t) => {
			t = (t || '').toLowerCase().trim();
			if (!t || bad(t)) return false;
			if (t === 'join' || t === 'join meeting' || t === 'войти' || t === 'присоединиться' || t === 'приєднатися') return true;
			if (t.includes('join meeting') || t.includes('присоединиться') || t.includes('приєднатися')) return true;
			if (t.includes('join') && !bad(t)) return true;
			return false;
		};
		for (const b of document.querySelectorAll('button, [role="button"], input[type="submit"], a')) {
			const t = ((b.innerText || b.textContent || '') + ' ' + (b.getAttribute('aria-label') || '')).trim();
			const disabled = b.disabled || b.getAttribute('aria-disabled') === 'true';
			const style = window.getComputedStyle(b);
			const visible = style && style.display !== 'none' && style.visibility !== 'hidden' && style.opacity !== '0';
			if (disabled || !visible || !isJoin(t)) continue;
			b.scrollIntoView({block:'center'}); b.focus(); b.click();
			b.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, view: window }));
			return t.slice(0, 60);
		}
		return '';
	}`)
	return err == nil && res != nil && res.Value.Str() != ""
}

func ensureAudioAndMic(page *rod.Page) {
	_, _ = page.Eval(`() => {
		const keys = ['join audio', 'computer audio', 'звук с компьютера', 'аудио с компьютера', 'join audio by computer'];
		for (const b of document.querySelectorAll('button, [role="button"]')) {
			const t = ((b.innerText||'') + ' ' + (b.getAttribute('aria-label')||'')).toLowerCase();
			if (b.disabled) continue;
			for (const k of keys) { if (t.includes(k)) { b.click(); return true; } }
		}
		return false;
	}`)
	_, _ = page.Eval(`() => {
		const isUnmute = (s) => {
			s = (s || '').toLowerCase();
			if (!s) return false;
			if (s.includes('unmute')) return true;
			if (s.includes('включить микрофон') || s.includes('включить звук') || s.includes('ввімкнути мікрофон')) return true;
			if (s.includes('mute') && !s.includes('unmute')) return false;
			return false;
		};
		for (const el of document.querySelectorAll('button, [role="button"], [aria-label]')) {
			const aria = el.getAttribute('aria-label') || '';
			const text = el.innerText || el.textContent || '';
			if (!isUnmute(aria) && !isUnmute(text)) continue;
			const style = window.getComputedStyle(el);
			if (style.display === 'none' || style.visibility === 'hidden') continue;
			el.click();
			return true;
		}
		return false;
	}`)
}

func ensureVideo(page *rod.Page) {
	_, _ = page.Eval(`() => {
		const isStart = (s) => {
			s = (s || '').toLowerCase();
			if (!s) return false;
			if (s.includes('stop video') || s.includes('выключить видео') || s.includes('stop my video')) return false;
			if (s.includes('start video') || s.includes('start my video')) return true;
			if (s.includes('включить видео') || s.includes('увімкнути відео')) return true;
			return false;
		};
		for (const el of document.querySelectorAll('button, [role="button"], [aria-label]')) {
			const aria = el.getAttribute('aria-label') || '';
			const text = el.innerText || el.textContent || '';
			if (!isStart(aria) && !isStart(text)) continue;
			const style = window.getComputedStyle(el);
			if (style.display === 'none' || style.visibility === 'hidden') continue;
			el.click();
			return true;
		}
		return false;
	}`)
}

func microMove(page *rod.Page) {
	// Более естественные траектории мыши: несколько шагов с паузами
	steps := 2 + rand.Intn(4)
	cx, cy := 400+rand.Intn(400), 250+rand.Intn(300)
	for i := 0; i < steps; i++ {
		cx += rand.Intn(180) - 90
		cy += rand.Intn(120) - 60
		if cx < 50 {
			cx = 50
		}
		if cy < 50 {
			cy = 50
		}
		if cx > 1800 {
			cx = 1800
		}
		if cy > 1000 {
			cy = 1000
		}
		_ = page.Mouse.MoveTo(proto.NewPoint(float64(cx), float64(cy)))
		humanDelay(40, 140)
	}
}

func pageText(page *rod.Page) string {
	el, err := page.Element("body")
	if err != nil {
		return ""
	}
	t, _ := el.Text()
	return t
}

func saveDebug(page *rod.Page, id int, tag string) {
	path := filepath.Join("debug", fmt.Sprintf("bot%d-%s-%d.png", id, tag, time.Now().Unix()))
	data, err := page.Screenshot(false, nil)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0644)
}

func humanDelay(minMs, maxMs int) {
	if maxMs <= minMs {
		maxMs = minMs + 1
	}
	time.Sleep(time.Duration(minMs+rand.Intn(maxMs-minMs)) * time.Millisecond)
}

func clickByText(page *rod.Page, texts []string, timeout time.Duration) bool {
	for _, t := range texts {
		el, err := page.Timeout(timeout).ElementR("button", "(?i)"+regexp.QuoteMeta(t))
		if err == nil && el != nil {
			_ = el.Click(proto.InputMouseButtonLeft, 1)
			return true
		}
	}
	return false
}
