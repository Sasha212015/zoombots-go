package main

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, pageHTML)
}

// handleDesktopStream exposes a view-only JPEG stream of the Xvfb desktop.
func handleDesktopStream(w http.ResponseWriter, r *http.Request) {
	cmd := exec.CommandContext(r.Context(), "ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "x11grab", "-framerate", "2", "-video_size", "1920x1080", "-i", ":99.0",
		"-vf", "scale=960:-1", "-q:v", "7", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "Не удалось запустить поток рабочего стола", http.StatusServiceUnavailable)
		return
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		http.Error(w, "Не удалось запустить поток рабочего стола", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	reader := bufio.NewReader(pipe)
	frame := make([]byte, 0, 128*1024)
	for {
		b, err := reader.ReadByte()
		if err != nil {
			return
		}
		frame = append(frame, b)
		if len(frame) >= 2 && frame[len(frame)-2] == 0xff && frame[len(frame)-1] == 0xd9 {
			_, _ = fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			if _, err := bytes.NewReader(frame).WriteTo(w); err != nil {
				return
			}
			if _, err := w.Write([]byte("\r\n")); err != nil {
				return
			}
			flusher.Flush()
			frame = frame[:0]
		}
	}
}

func loadNamesFile(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var list []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		list = append(list, line)
	}
	namesMu.Lock()
	namesList = list
	namesMu.Unlock()
}

func shuffleNames() {
	namesMu.Lock()
	defer namesMu.Unlock()
	rand.Shuffle(len(namesList), func(i, j int) {
		namesList[i], namesList[j] = namesList[j], namesList[i]
	})
	fakeSeq = 0
}

func nextDisplayName(id int, prefix string, fake bool) string {
	if !fake {
		return fmt.Sprintf("%s%d", prefix, id)
	}
	namesMu.Lock()
	defer namesMu.Unlock()
	if len(namesList) == 0 {
		return fmt.Sprintf("%s%d", prefix, id)
	}
	idx := fakeSeq
	fakeSeq++
	n := len(namesList)
	base := namesList[idx%n]
	wave := idx / n
	if wave == 0 {
		return base
	}
	return base + strconv.Itoa(wave)
}

func loadSecretKey(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(key) != 32 {
		return fmt.Errorf("secret.key must be 64 hex chars (32 bytes), err=%v len=%d", err, len(key))
	}
	secretKey = key
	return nil
}

func cryptDecrypt(token string) (string, error) {
	data, err := base64.RawURLEncoding.DecodeString(strings.Trim(token, "/ "))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(secretKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(data) < ns {
		return "", fmt.Errorf("token too short")
	}
	plain, err := gcm.Open(nil, data[:ns], data[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func resolveZoomURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty url")
	}
	toParse := raw
	if !strings.Contains(toParse, "://") {
		toParse = "https://" + toParse
	}
	u, err := url.Parse(toParse)
	if err != nil {
		return raw, nil
	}
	host := strings.ToLower(u.Hostname())
	if host != "zoomp.pp.ua" && host != "www.zoomp.pp.ua" {
		return raw, nil
	}
	if len(secretKey) != 32 {
		return "", fmt.Errorf("secret.key not loaded")
	}
	path := u.Path
	var tok string
	if strings.HasPrefix(path, "/go/") {
		tok = strings.Trim(strings.TrimPrefix(path, "/go/"), "/")
	} else {
		tok = strings.Trim(path, "/")
	}
	if i := strings.LastIndex(tok, "/"); i >= 0 {
		tok = tok[i+1:]
	}
	if tok == "" {
		return "", fmt.Errorf("empty token")
	}
	dest, err := cryptDecrypt(tok)
	if err != nil {
		return "", fmt.Errorf("decrypt: %w", err)
	}
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", fmt.Errorf("empty decrypt")
	}
	return dest, nil
}

func scanModes() {
	entries, err := os.ReadDir(modesDir)
	if err != nil {
		return
	}
	var list []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if modeValid(name) {
			list = append(list, name)
		}
	}
	modesMu.Lock()
	modesList = list
	if currentMode == "" && len(list) > 0 {
		currentMode = list[0]
	}
	modesMu.Unlock()
}

func modeValid(name string) bool {
	base := filepath.Join(modesDir, name)
	if _, err := os.Stat(filepath.Join(base, "name.txt")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(base, "video.mp4")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(base, "pic.png")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(base, "audio.mp3")); err != nil {
		return false
	}
	return true
}

func modeNamePrefix(mode string) string {
	b, err := os.ReadFile(filepath.Join(modesDir, mode, "name.txt"))
	if err != nil {
		return mode
	}
	n := strings.TrimSpace(string(b))
	if n == "" {
		return mode
	}
	return n
}

func sanitizeMode(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func handleModes(w http.ResponseWriter, r *http.Request) {
	scanModes()
	modesMu.RLock()
	list := append([]string(nil), modesList...)
	modesMu.RUnlock()
	type modeRow struct {
		Name          string `json:"name"`
		Y4MPercent    int    `json:"y4m_percent"`
		Y4MReady      bool   `json:"y4m_ready"`
		Y4MConverting bool   `json:"y4m_converting"`
		Y4MError      string `json:"y4m_error,omitempty"`
	}
	rows := make([]modeRow, 0, len(list))
	for _, name := range list {
		st := getY4MStatus(name)
		rows = append(rows, modeRow{
			Name:          name,
			Y4MPercent:    st.Percent,
			Y4MReady:      st.Ready,
			Y4MConverting: st.Converting,
			Y4MError:      st.Error,
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"modes": rows})
}

func handleGroups(w http.ResponseWriter, r *http.Request) {
	groupsMu.Lock()
	defer groupsMu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if groups == nil {
		_ = json.NewEncoder(w).Encode([]BotGroup{})
		return
	}
	_ = json.NewEncoder(w).Encode(groups)
}

func handleGroupAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if running.Load() {
		http.Error(w, "cannot edit groups while running", 400)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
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

	groupsMu.Lock()
	g := BotGroup{ID: nextGroupID, Mode: mode, Count: count, FakeNames: fake}
	nextGroupID++
	groups = append(groups, g)
	groupsMu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(g)
}

func handleGroupDel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if running.Load() {
		http.Error(w, "cannot edit groups while running", 400)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	id, err := strconv.Atoi(strings.TrimSpace(r.FormValue("id")))
	if err != nil {
		http.Error(w, "invalid id", 400)
		return
	}
	groupsMu.Lock()
	out := groups[:0]
	for _, g := range groups {
		if g.ID != id {
			out = append(out, g)
		}
	}
	groups = out
	groupsMu.Unlock()
	fmt.Fprint(w, "ok")
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	status, since := getStatus()
	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":       status,
		"status_since": since.Format(time.RFC3339),
	})
}

func handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", 405)
		return
	}
	if cancelFn != nil {
		cancelFn()
	}
	setStatus("Stopping...")
	go func() {
		time.Sleep(8 * time.Second)
		if running.Load() {
			running.Store(false)
			setStatus("Stopped")
		}
	}()
	fmt.Fprint(w, "ok")
}
