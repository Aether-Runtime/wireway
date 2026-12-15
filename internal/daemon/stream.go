package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/Aether-Runtime/wireway/event"
)

// LocalSource supplies an in-process event stream when config.toml sets
// server = "local". The daemon does not depend on any specific source package.
type LocalSource interface {
	Fingerprint() string
	Stream(ctx context.Context, after int64, onStatus func(error), emit func(event.Message) error) error
}

func (d *Daemon) configureStream(server, token, localHash string) {
	streamID := fmt.Sprintf("%x", sha256.Sum256([]byte(server+"\x00"+token+"\x00"+localHash)))
	if d.streamKey == streamID {
		return
	}
	d.streamKey = streamID
	if d.stopStream != nil {
		d.stopStream()
		d.stopStream = nil
	}
	if server == "" {
		d.stream = "offline"
		return
	}
	cursorKey := fmt.Sprintf("seq:%x", sha256.Sum256([]byte(server)))
	ctx, cancel := context.WithCancel(d.ctx)
	d.stopStream = cancel
	if server == "local" {
		d.stream = "polling"
		d.tasks.Go(func() { d.connectLocal(ctx, cursorKey) })
		return
	}
	d.stream = "connecting"
	d.tasks.Go(func() { d.connect(ctx, server, token, cursorKey) })
}

func (d *Daemon) connectLocal(ctx context.Context, key string) {
	if d.local == nil {
		d.setStreamStatus(ctx, "error: local event source unavailable")
		return
	}
	backoff := 500 * time.Millisecond
	const maxBackoff = 30 * time.Second
	for ctx.Err() == nil {
		d.setStreamStatus(ctx, "polling")
		d.mu.Lock()
		rawCursor := d.db.Get(key)
		d.mu.Unlock()
		cursor, _ := strconv.ParseInt(rawCursor, 10, 64)
		err := d.local.Stream(ctx, cursor, func(pollErr error) {
			if pollErr != nil {
				d.setStreamStatus(ctx, "poll error: "+pollErr.Error())
			} else {
				d.setStreamStatus(ctx, "polling")
				backoff = 500 * time.Millisecond
			}
		}, func(m event.Message) error {
			return d.receive(ctx, key, m)
		})
		if err != nil && ctx.Err() == nil {
			d.setStreamStatus(ctx, "error: "+err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

func (d *Daemon) connect(ctx context.Context, server, token, key string) {
	backoff := 500 * time.Millisecond
	const maxBackoff = 30 * time.Second
	for ctx.Err() == nil {
		d.mu.Lock()
		cursor := d.db.Get(key)
		d.mu.Unlock()
		if cursor == "" {
			cursor = "0"
		}
		endpoint := "ws" + strings.TrimPrefix(server, "http") + "/v1/stream?after=" + cursor
		connected, status := d.readStream(ctx, endpoint, token, key)
		if connected {
			backoff = 500 * time.Millisecond
		}
		d.setStreamStatus(ctx, status)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

func (d *Daemon) setStreamStatus(ctx context.Context, status string) {
	d.mu.Lock()
	prev := d.stream
	if ctx.Err() == nil {
		d.stream = status
	}
	d.mu.Unlock()
	if ctx.Err() == nil && status != prev {
		fmt.Fprintf(os.Stderr, "wireway: stream %s\n", status)
	}
}

func (d *Daemon) readStream(ctx context.Context, endpoint, token, key string) (bool, string) {
	headers := http.Header{}
	if token != "" {
		headers.Set("Authorization", "Bearer "+token)
	}
	ws, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return false, "unauthorized"
		}
		return false, "reconnecting"
	}
	defer ws.CloseNow()
	ws.SetReadLimit(32 << 20)
	d.setStreamStatus(ctx, "connected")
	for {
		_, body, err := ws.Read(ctx)
		if err != nil {
			return true, "reconnecting"
		}
		var message event.Message
		if json.Unmarshal(body, &message) != nil {
			return true, "reconnecting"
		}
		if err := d.receive(ctx, key, message); err != nil {
			return true, "reconnecting"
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
