package main

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

func wcURL(raw string) string {
	if strings.Contains(raw, "/wc/") {
		return raw
	}
	re := regexp.MustCompile(`/j/(\d+)`)
	m := re.FindStringSubmatch(raw)
	if len(m) < 2 {
		return raw
	}
	pwd := ""
	if i := strings.Index(raw, "pwd="); i >= 0 {
		pwd = raw[i+4:]
		if j := strings.IndexAny(pwd, "&?#"); j >= 0 {
			pwd = pwd[:j]
		}
	}
	return fmt.Sprintf("https://app.zoom.us/wc/%s/join?pwd=%s", m[1], pwd)
}

func grantMedia(page *rod.Page, origin string) {
	_ = proto.BrowserGrantPermissions{
		Origin:      origin,
		Permissions: []proto.BrowserPermissionType{proto.BrowserPermissionTypeVideoCapture, proto.BrowserPermissionTypeAudioCapture},
	}.Call(page)
	_ = proto.BrowserGrantPermissions{
		Permissions: []proto.BrowserPermissionType{proto.BrowserPermissionTypeVideoCapture, proto.BrowserPermissionTypeAudioCapture},
	}.Call(page)
}

func stillOnJoinForm(page *rod.Page) bool {
	_, err := page.Timeout(600 * time.Millisecond).Element("#input-for-name")
	return err == nil
}

func isJoiningOrInMeeting(page *rod.Page) bool {
	t := strings.ToLower(pageText(page))
	keys := []string{
		"joining", "joining meeting", "connecting", "please wait",
		"подключ", "загруз", "ожидан", "joining the meeting",
	}
	for _, k := range keys {
		if strings.Contains(t, k) {
			return true
		}
	}
	return !stillOnJoinForm(page)
}
