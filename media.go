package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type modeY4MInfo struct {
	Percent    int    `json:"y4m_percent"`
	Ready      bool   `json:"y4m_ready"`
	Converting bool   `json:"y4m_converting"`
	Error      string `json:"y4m_error,omitempty"`
}

var (
	y4mMu     sync.RWMutex
	y4mStatus = map[string]*modeY4MInfo{}
)

func modeCacheDir(mode string) string {
	return filepath.Join("cache", sanitizeMode(mode))
}

func fullY4MPath(mode string) string {
	return filepath.Join(modeCacheDir(mode), "full.y4m")
}

func fullHashPath(mode string) string {
	return filepath.Join(modeCacheDir(mode), "full.hash")
}

func shortCamPath(mode string) string {
	return filepath.Join(modeCacheDir(mode), "cam.y4m")
}

func wavPath(mode string) string {
	return filepath.Join(modeCacheDir(mode), "audio.wav")
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readStoredHash(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeStoredHash(path, hash string) error {
	return os.WriteFile(path, []byte(hash+"\n"), 0644)
}

func setY4MStatus(mode string, percent int, ready, converting bool, errMsg string) {
	y4mMu.Lock()
	defer y4mMu.Unlock()
	y4mStatus[mode] = &modeY4MInfo{
		Percent:    percent,
		Ready:      ready,
		Converting: converting,
		Error:      errMsg,
	}
}

func getY4MStatus(mode string) modeY4MInfo {
	y4mMu.RLock()
	defer y4mMu.RUnlock()
	if s, ok := y4mStatus[mode]; ok && s != nil {
		return *s
	}
	return modeY4MInfo{}
}

func isY4MReady(mode string) bool {
	return getY4MStatus(mode).Ready
}

func modesY4MReady(modes []string) (bool, []string) {
	var bad []string
	for _, m := range modes {
		mp4 := filepath.Join(modesDir, m, "video.mp4")
		if _, err := os.Stat(mp4); err != nil {
			continue
		}
		if !isY4MReady(m) {
			bad = append(bad, m)
		}
	}
	return len(bad) == 0, bad
}

func waitFileReady(path string, minBytes int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		st, err := os.Stat(path)
		if err != nil {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if st.Size() < minBytes {
			lastErr = fmt.Errorf("%s too small (%d)", path, st.Size())
			time.Sleep(50 * time.Millisecond)
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		buf := make([]byte, 64)
		_, err = f.Read(buf)
		_ = f.Close()
		if err != nil {
			lastErr = err
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("timeout waiting %s", path)
	}
	return lastErr
}

func probeDurationSec(path string) float64 {
	cmd := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return 0
	}
	s := strings.TrimSpace(string(out))
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return 0
	}
	return f
}

func convertFullY4M(mode, mp4 string) error {
	outDir := modeCacheDir(mode)
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return err
	}
	srcHash, err := fileSHA256(mp4)
	if err != nil {
		return err
	}
	dst := fullY4MPath(mode)
	hashFile := fullHashPath(mode)

	if st, err := os.Stat(dst); err == nil && st.Size() > 512 {
		if readStoredHash(hashFile) == srcHash {
			setY4MStatus(mode, 100, true, false, "")
			return nil
		}
	}

	setY4MStatus(mode, 0, false, true, "")
	duration := probeDurationSec(mp4)
	vf := "scale=480:360:force_original_aspect_ratio=decrease,pad=480:360:(ow-iw)/2:(oh-ih)/2,fps=10,format=yuv420p"
	tmp := dst + ".tmp"

	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-progress", "pipe:1", "-i", mp4, "-vf", vf, "-an", "-f", "yuv4mpegpipe", tmp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		setY4MStatus(mode, 0, false, false, err.Error())
		return err
	}
	if err := cmd.Start(); err != nil {
		setY4MStatus(mode, 0, false, false, err.Error())
		return err
	}

	sc := bufio.NewScanner(stdout)
	var lastOutMs int64
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "out_time_ms=") {
			v := strings.TrimPrefix(line, "out_time_ms=")
			if ms, e := strconv.ParseInt(v, 10, 64); e == nil {
				lastOutMs = ms
				if duration > 0 {
					pct := int(float64(ms) / (duration * 1000) * 100)
					if pct > 99 {
						pct = 99
					}
					if pct < 0 {
						pct = 0
					}
					setY4MStatus(mode, pct, false, true, "")
				}
			}
		}
		if line == "progress=end" {
			break
		}
	}
	_ = lastOutMs
	if err := cmd.Wait(); err != nil {
		_ = os.Remove(tmp)
		detail := strings.TrimSpace(stderr.String())
		message := err.Error()
		if detail != "" {
			message += ": " + detail
		}
		setY4MStatus(mode, 0, false, false, message)
		return fmt.Errorf("ffmpeg full y4m: %s", message)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		setY4MStatus(mode, 0, false, false, err.Error())
		return err
	}
	if err := writeStoredHash(hashFile, srcHash); err != nil {
		setY4MStatus(mode, 0, false, false, err.Error())
		return err
	}
	setY4MStatus(mode, 100, true, false, "")
	fmt.Println("[y4m]", mode, "ready")
	return nil
}

func ensureAudio(mode string) (string, error) {
	base := filepath.Join(modesDir, mode)
	outDir := modeCacheDir(mode)
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", err
	}
	wav := wavPath(mode)
	mp4 := filepath.Join(base, "video.mp4")
	mp3 := filepath.Join(base, "audio.mp3")

	src := ""
	if _, err := os.Stat(mp4); err == nil {
		src = mp4
	} else if _, err := os.Stat(mp3); err == nil {
		src = mp3
	} else {
		return "", fmt.Errorf("no audio source")
	}
	if needRebuild(wav, src) {
		cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
			"-i", src, "-t", "120", "-vn", "-ac", "1", "-ar", "48000", wav)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("audio: %v (%s)", err, out)
		}
	}
	return filepath.Abs(wav)
}

// prepareMedia: prefer full preconverted y4m; fallback=true → first 10 frames (old scheme).
func prepareMedia(mode string, fallback bool) (string, string, error) {
	base := filepath.Join(modesDir, mode)
	outDir := modeCacheDir(mode)
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	mp4 := filepath.Join(base, "video.mp4")
	pic := filepath.Join(base, "pic.png")
	vf := "scale=480:360:force_original_aspect_ratio=decrease,pad=480:360:(ow-iw)/2:(oh-ih)/2,fps=10,format=yuv420p"

	var cam string
	if _, err := os.Stat(mp4); err == nil {
		full := fullY4MPath(mode)
		hashFile := fullHashPath(mode)
		srcHash, herr := fileSHA256(mp4)
		if herr == nil {
			if st, e := os.Stat(full); e == nil && st.Size() > 512 && readStoredHash(hashFile) == srcHash {
				cam = full
				setY4MStatus(mode, 100, true, false, "")
			}
		}
		if cam == "" {
			if !fallback {
				return "", "", fmt.Errorf("y4m not ready")
			}
			cam = shortCamPath(mode)
			if needRebuild(cam, mp4) {
				fmt.Println("[media]", mode, "fallback: first 10 frames")
				cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
					"-i", mp4, "-frames:v", "10", "-vf", vf, "-an", cam)
				if out, err := cmd.CombinedOutput(); err != nil {
					return "", "", fmt.Errorf("video from mp4: %v (%s)", err, out)
				}
			}
		}
	} else {
		cam = shortCamPath(mode)
		if needRebuild(cam, pic) {
			cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
				"-f", "image2", "-loop", "1", "-i", pic, "-frames:v", "10", "-vf", vf, cam)
			if out, err := cmd.CombinedOutput(); err != nil {
				return "", "", fmt.Errorf("video: %v (%s)", err, out)
			}
		}
		setY4MStatus(mode, 100, true, false, "")
	}

	wav, err := ensureAudio(mode)
	if err != nil {
		return "", "", err
	}
	camAbs, err := filepath.Abs(cam)
	if err != nil {
		return "", "", err
	}
	if err := waitFileReady(camAbs, 512, 5*time.Second); err != nil {
		return "", "", fmt.Errorf("camera file: %w", err)
	}
	if err := waitFileReady(wav, 256, 5*time.Second); err != nil {
		return "", "", fmt.Errorf("audio file: %w", err)
	}
	return camAbs, wav, nil
}

func needRebuild(dst, src string) bool {
	d, e1 := os.Stat(dst)
	s, e2 := os.Stat(src)
	if e1 != nil || e2 != nil {
		return true
	}
	return d.ModTime().Before(s.ModTime())
}

// background: convert all mp4 modes to full y4m, hash-check each run
func startY4MPreconvert() {
	go func() {
		for {
			scanModes()
			modesMu.RLock()
			list := append([]string(nil), modesList...)
			modesMu.RUnlock()
			for _, mode := range list {
				mp4 := filepath.Join(modesDir, mode, "video.mp4")
				if _, err := os.Stat(mp4); err != nil {
					setY4MStatus(mode, 100, true, false, "")
					continue
				}
				srcHash, err := fileSHA256(mp4)
				if err != nil {
					setY4MStatus(mode, 0, false, false, err.Error())
					continue
				}
				dst := fullY4MPath(mode)
				hashFile := fullHashPath(mode)
				if st, err := os.Stat(dst); err == nil && st.Size() > 512 && readStoredHash(hashFile) == srcHash {
					setY4MStatus(mode, 100, true, false, "")
					continue
				}
				setY4MStatus(mode, 0, false, true, "")
				if err := convertFullY4M(mode, mp4); err != nil {
					fmt.Println("[y4m]", mode, "error:", err)
				}
			}
			time.Sleep(5 * time.Second)
		}
	}()
}
