package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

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

// First ~10 video frames loop in Chrome; audio independent (up to 120s).
func prepareMedia(mode string) (string, string, error) {
	base := filepath.Join(modesDir, mode)
	outDir := filepath.Join("cache", sanitizeMode(mode))
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", "", err
	}
	cam := filepath.Join(outDir, "cam.y4m")
	wav := filepath.Join(outDir, "audio.wav")
	mp4 := filepath.Join(base, "video.mp4")
	pic := filepath.Join(base, "pic.png")
	mp3 := filepath.Join(base, "audio.mp3")
	vf := "scale=480:360:force_original_aspect_ratio=decrease,pad=480:360:(ow-iw)/2:(oh-ih)/2,fps=10,format=yuv420p"

	if _, err := os.Stat(mp4); err == nil {
		if needRebuild(cam, mp4) {
			fmt.Println("[media]", mode, "video: first 10 frames")
			cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
				"-i", mp4, "-frames:v", "10", "-vf", vf, "-an", cam)
			if out, err := cmd.CombinedOutput(); err != nil {
				return "", "", fmt.Errorf("video from mp4: %v (%s)", err, out)
			}
		} else {
			fmt.Println("[media]", mode, "video cache hit")
		}
		if needRebuild(wav, mp4) {
			fmt.Println("[media]", mode, "audio independent")
			cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
				"-i", mp4, "-t", "120", "-vn", "-ac", "1", "-ar", "48000", wav)
			if out, err := cmd.CombinedOutput(); err != nil {
				return "", "", fmt.Errorf("audio from mp4: %v (%s)", err, out)
			}
		}
	} else {
		if needRebuild(cam, pic) {
			fmt.Println("[media]", mode, "still frames")
			cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
				"-f", "image2", "-loop", "1", "-i", pic, "-frames:v", "10", "-vf", vf, cam)
			if out, err := cmd.CombinedOutput(); err != nil {
				return "", "", fmt.Errorf("video: %v (%s)", err, out)
			}
		}
		if needRebuild(wav, mp3) {
			cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
				"-i", mp3, "-t", "120", "-ac", "1", "-ar", "48000", wav)
			if out, err := cmd.CombinedOutput(); err != nil {
				return "", "", fmt.Errorf("audio: %v (%s)", err, out)
			}
		}
	}

	camAbs, err := filepath.Abs(cam)
	if err != nil {
		return "", "", err
	}
	wavAbs, err := filepath.Abs(wav)
	if err != nil {
		return "", "", err
	}
	if err := waitFileReady(camAbs, 512, 5*time.Second); err != nil {
		return "", "", fmt.Errorf("camera file: %w", err)
	}
	if err := waitFileReady(wavAbs, 256, 5*time.Second); err != nil {
		return "", "", fmt.Errorf("audio file: %w", err)
	}
	return camAbs, wavAbs, nil
}

func needRebuild(dst, src string) bool {
	d, e1 := os.Stat(dst)
	s, e2 := os.Stat(src)
	if e1 != nil || e2 != nil {
		return true
	}
	return d.ModTime().Before(s.ModTime())
}
