package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"wireway/event"
)

func (d *Daemon) configureStream(server, token string) {
	key := fmt.Sprintf("seq:%x", sha256.Sum256([]byte(server+token)))
	if d.streamKey == key {
		return
	}
	d.streamKey = key
	if d.stopStream != nil {
		d.stopStream()
	}
	if token == "" {
		d.stream = "signed out"
		return
	}
	ctx, cancel := context.WithCancel(d.ctx)
	d.stopStream = cancel
	d.stream = "connecting"
	d.tasks.Go(func() { d.connect(ctx, server, token, key) })
}

func (d *Daemon) connect(ctx context.Context, server, token, key string) {
	for ctx.Err() == nil {
		d.mu.Lock()
		cursor := d.db.Get(key)
		d.mu.Unlock()
		if cursor == "" {
			cursor = "0"
		}
		endpoint := "ws" + strings.TrimPrefix(server, "http") + "/v1/stream?after=" + cursor
		d.readStream(ctx, endpoint, token, key)
		d.setStreamStatus(ctx, "reconnecting")
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (d *Daemon) setStreamStatus(ctx context.Context, status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() == nil {
		d.stream = status
	}
}

func (d *Daemon) readStream(ctx context.Context, endpoint, token, key string) {
	headers := http.Header{"Authorization": {"Bearer " + token}}
	ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(32 << 20)
	d.setStreamStatus(ctx, "connected")
	for {
		_, body, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var message event.Message
		if json.Unmarshal(body, &message) != nil {
			return
		}
		if err := d.receive(ctx, key, message); err != nil {
			return
		}
	}
}

func (d *Daemon) receive(ctx context.Context, key string, message event.Message) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if message.Gap {
		d.db.Set("gap", "true")
		return nil
	}
	var err error
	d.db.Atomic(func() {
		err = d.ingest(message.Event, false)
		if err == nil {
			d.db.Set(key, fmt.Sprint(message.Seq))
		}
	})
	d.dispatch()
	return err
}
