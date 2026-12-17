package main

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/index.html
var pageHTML string

var (
	kickedRe   = regexp.MustCompile(`(?is)(you have been removed|removed by the host|previously removed|не можете вернуться в конференцию|вас удалил|удалил организатор)`)
	botBlockRe = regexp.MustCompile(`(?is)(automated bots? aren'?t allowed|automated bots? are not allowed|ботам не разрешено(?:\s+подключаться)?|bots? aren'?t allowed to join|bots? are not allowed to join|this meeting does not allow bots|ботам запрещено)`)
	captchaRe  = regexp.MustCompile(`(?is)(verify you are (a )?human|please verify you are human|complete the captcha|пройдите капчу|подтвердите.?что вы не робот)`)
	endedRe    = regexp.MustCompile(`(?is)(meeting has (been )?ended|this meeting has ended|собрание.{0,20}заверш)`)
)

var userAgents = []string{
	// Chrome 158/159 — актуальные на декабрь 2026
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36",
}

var locales = []string{
	"ru-RU", "uk-UA", "ru-RU", "en-US", "en-GB",
	"uk-UA", "pl-PL", "de-DE", "ru-RU", "en-US",
}
var timezones = []string{
	"Europe/Kyiv", "Europe/Moscow", "Europe/Minsk",
	"Europe/Warsaw", "Europe/Berlin", "Europe/Bucharest",
	"Europe/Kyiv", "Europe/Moscow",
}

type BotGroup struct {
	ID        int    `json:"id"`
	Mode      string `json:"mode"`
	Count     int    `json:"count"`
	FakeNames bool   `json:"fake_names"`
}

var (
	banned      = map[int]bool{}
	bannedMu    sync.Mutex
	nextID      = 1
	idMu        sync.Mutex
	running     atomic.Bool
	cancelFn    context.CancelFunc
	statusMu    sync.Mutex
	statusMsg   = "Ready"
	statusSince = time.Now().UTC()

	modesDir    = "modes"
	modesMu     sync.RWMutex
	modesList   []string
	currentMode = ""

	secretKey []byte

	namesList []string
	namesMu   sync.Mutex
	fakeSeq   int

	groups      []BotGroup
	groupsMu    sync.Mutex
	nextGroupID = 1
)

func setStatus(s string) {
	statusMu.Lock()
	statusMsg = s
	statusSince = time.Now().UTC()
	statusMu.Unlock()
}

func getStatus() (string, time.Time) {
	statusMu.Lock()
	defer statusMu.Unlock()
	return statusMsg, statusSince
}

func main() {
	_ = os.MkdirAll("debug", 0755)
	_ = os.MkdirAll("cache", 0755)
	_ = os.MkdirAll(modesDir, 0755)

	if err := loadSecretKey("secret.key"); err != nil {
		fmt.Fprintln(os.Stderr, "secret.key:", err)
	}
	loadNamesFile("names.txt")

	scanModes()
	startY4MPreconvert()
	go func() {
		for {
			time.Sleep(3 * time.Second)
			scanModes()
			loadNamesFile("names.txt")
		}
	}()

	http.HandleFunc("/", handleIndex)
	http.HandleFunc("/desktop.jpg", handleDesktopFrame)
	http.HandleFunc("/start", handleStart)
	http.HandleFunc("/stop", handleStop)
	http.HandleFunc("/status", handleStatus)
	http.HandleFunc("/modes", handleModes)
	http.HandleFunc("/groups", handleGroups)
	http.HandleFunc("/groups/add", handleGroupAdd)
	http.HandleFunc("/groups/del", handleGroupDel)

	fmt.Println("Web GUI: http://0.0.0.0:8765")
	if err := http.ListenAndServe("0.0.0.0:8765", nil); err != nil {
		fmt.Fprintln(os.Stderr, "HTTP error:", err)
		os.Exit(1)
	}
}
