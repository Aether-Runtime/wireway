package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/rogpeppe/go-internal/testscript"

	"github.com/Aether-Runtime/wireway/event"
)

func TestScript(t *testing.T) {
	bin := t.TempDir()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", bin+"/wireway", ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	params := testscript.Params{
		Dir: "testdata/script",
		Setup: func(env *testscript.Env) error {
			server := httptest.NewServer(&eventLog{})
			env.Defer(server.Close)
			env.Setenv("URL", server.URL)
			env.Setenv("ROOT", root)
			env.Setenv("HARNESS", root+"/cmd/wireway/testdata/harness.py")
			env.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			env.Setenv("GORACE", os.Getenv("GORACE"))
			return nil
		},
	}
	if runtime.GOOS == "darwin" && len(os.TempDir()) > 30 {
		dir, err := os.MkdirTemp("/tmp", "ww-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		params.WorkdirRoot = dir
	}
	testscript.Run(t, params)
}

type eventLog struct {
	mu       sync.Mutex
	messages []event.Message
}

func (log *eventLog) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost {
		body, err := io.ReadAll(req.Body)
		if err != nil || !json.Valid(body) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		log.append(body)
		return
	}
	cursor, err := strconv.Atoi(req.URL.Query().Get("after"))
	if err != nil || cursor < 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	log.follow(w, req, cursor)
}

func (log *eventLog) append(body []byte) {
	log.mu.Lock()
	defer log.mu.Unlock()
	next := int64(len(log.messages) + 1)
	log.messages = append(log.messages, event.Message{Seq: next, Event: body})
}

func (log *eventLog) after(cursor int) []event.Message {
	log.mu.Lock()
	defer log.mu.Unlock()
	if cursor >= len(log.messages) {
		return nil
	}
	return log.messages[cursor:]
}

func (log *eventLog) follow(w http.ResponseWriter, req *http.Request, cursor int) {
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(req.Context())
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, message := range log.after(cursor) {
			if wsjson.Write(ctx, conn, message) != nil {
				return
			}
			cursor++
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
