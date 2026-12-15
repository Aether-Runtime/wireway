package stream

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/server/internal/db"
)

func Serve(store *db.DB, account string, w http.ResponseWriter, r *http.Request) {
	cursor, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || cursor < 0 {
		http.Error(w, "invalid cursor", http.StatusBadRequest)
		return
	}
	floor, err := store.StreamFloor(r.Context(), account)
	if err != nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(r.Context())
	if cursor < floor {
		if err := send(ctx, conn, event.Message{Gap: true}); err != nil {
			return
		}
		cursor = floor
	}
	follow(ctx, conn, store, account, cursor)
}

func send(ctx context.Context, conn *websocket.Conn, message event.Message) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return wsjson.Write(ctx, conn, message)
}

func follow(ctx context.Context, conn *websocket.Conn, store *db.DB, account string, cursor int64) {
	poll := time.NewTicker(300 * time.Millisecond)
	defer poll.Stop()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		messages, err := store.Read(ctx, account, cursor)
		if err != nil {
			return
		}
		for _, message := range messages {
			if err := send(ctx, conn, message); err != nil {
				return
			}
			cursor = message.Seq
		}
		if len(messages) == db.BatchSize {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-heartbeat.C:
			timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(timeout)
			cancel()
			if err != nil {
				return
			}
		}
	}
}
