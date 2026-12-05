package web

import (
	"net/http"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/esm-dev/esm.sh/internal/website"
	"github.com/gorilla/websocket"
)

func (s *Handler) ServeHmrWS(w http.ResponseWriter, r *http.Request) {
	root, err := os.OpenRoot(s.config.AppDir)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	defer root.Close()
	var upgrader websocket.Upgrader
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(8192)
	done := make(chan struct{})
	var mu sync.Mutex
	watched := map[string]time.Time{}
	go func() {
		defer close(done)
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			name, ok := strings.CutPrefix(string(msg), "watch:/")
			if !ok || name == "" || path.Clean(name) != name || strings.ContainsAny(name, "\\:") || strings.Contains("/"+name, "/.") || !website.Supported(name) {
				continue
			}
			mu.Lock()
			if _, found := watched[name]; !found && len(watched) < website.MaxFiles {
				var mod time.Time
				if fi, e := root.Stat(name); e == nil {
					mod = fi.ModTime()
				}
				watched[name] = mod
			}
			mu.Unlock()
		}
	}()
	defer func() { conn.Close(); <-done }()
	timer := time.NewTicker(150 * time.Millisecond)
	defer timer.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case <-timer.C:
			mu.Lock()
			var messages []string
			for name, previous := range watched {
				var mod time.Time
				if fi, e := root.Stat(name); e == nil {
					mod = fi.ModTime()
				}
				if !mod.Equal(previous) {
					kind := "modify"
					if mod.IsZero() {
						kind = "remove"
					} else if previous.IsZero() {
						kind = "create"
					}
					watched[name] = mod
					messages = append(messages, kind+":/"+name)
				}
			}
			mu.Unlock()
			for _, msg := range messages {
				conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
					return
				}
			}
		}
	}
}
