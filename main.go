package main

import (
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/index.html
var pageHTML string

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
	statusLog   = []string{"Ready"}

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
	statusLog = append(statusLog, statusSince.Format("15:04:05")+"  "+s)
	if len(statusLog) > 8 {
		statusLog = append([]string(nil), statusLog[len(statusLog)-8:]...)
	}
	statusMu.Unlock()
}

func getStatus() (string, time.Time) {
	statusMu.Lock()
	defer statusMu.Unlock()
	return statusMsg, statusSince
}

func getStatusLog() []string {
	statusMu.Lock()
	defer statusMu.Unlock()
	return append([]string(nil), statusLog...)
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
