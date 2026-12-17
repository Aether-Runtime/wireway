package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/hosted"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
)

// Protocol versions Request and Frame. Bump it whenever either changes
// shape or meaning: a CLI and a daemon from builds with different
// protocols refuse each other instead of dropping what they don't know.
const Protocol = 2

type Request struct {
	Protocol int               `json:"protocol"`
	Op       string            `json:"op"`
	ID       string            `json:"id"`
	Source   string            `json:"source"`
	Params   map[string]string `json:"params"`
	Parent   string            `json:"parent"`

	Dir    string   `json:"dir"`
	Thread string   `json:"thread"`
	Ensure string   `json:"ensure"`
	Term   string   `json:"term"`
	Args   []string `json:"args"`
	Detach bool     `json:"detach"`

	Trigger string `json:"trigger"`
	Since   string `json:"since"`
	On      string `json:"on"`
	Follow  bool   `json:"follow"`
	Active  bool   `json:"active"`
	Count   bool   `json:"count"`

	Sub   Subscription `json:"sub"`
	Event []byte       `json:"event"`
}

// WriteRequest sends req to the daemon, stamped with this build's Protocol.
func WriteRequest(w io.Writer, req Request) error {
	req.Protocol = Protocol
	return json.NewEncoder(w).Encode(req)
}

// decodeRequest checks the protocol before anything else, so a mismatched
// client hears that rather than a complaint about a field.
func decodeRequest(line []byte) (Request, int, error) {
	var version struct {
		Protocol int `json:"protocol"`
	}
	if err := event.DecodeJSON(line, &version); err != nil {
		return Request{}, 64, fmt.Errorf("invalid request: %w", err)
	}
	if version.Protocol != Protocol {
		return Request{}, 75, protocolMismatch(version.Protocol)
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	var req Request
	if err := decoder.Decode(&req); err != nil {
		return Request{}, 64, fmt.Errorf("invalid request: %w", err)
	}
	return req, 0, nil
}

func protocolMismatch(client int) error {
	if client > Protocol {
		restart := "systemctl --user restart wireway.service"
		if runtime.GOOS == "darwin" {
			restart = "wireway daemon install"
		}
		return fmt.Errorf("the daemon is older than this wireway (socket protocol %d, daemon %d): restart it with %s", client, Protocol, restart)
	}
	return fmt.Errorf("this wireway is older than the daemon (socket protocol %d, daemon %d): put the daemon's wireway build first on PATH", client, Protocol)
}

type Frame struct {
	Started string          `json:"started,omitempty"`
	Out     []byte          `json:"stdout,omitempty"`
	Err     []byte          `json:"stderr,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
	Message string          `json:"error,omitempty"`
	Code    int             `json:"code,omitempty"`
	Done    bool            `json:"done,omitempty"`
}

func reply(v any) Frame { return Frame{Value: store.JSON(v), Done: true} }

func problem(code int, msg string) Frame { return Frame{Code: code, Message: msg, Done: true} }

type sender func(Frame) error

func (d *Daemon) handle(conn net.Conn) {
	input := bufio.NewReader(conn)
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	line, err := input.ReadBytes('\n')
	if err != nil {
		return
	}
	conn.SetReadDeadline(time.Time{})
	encoder := json.NewEncoder(conn)
	send := func(frame Frame) error {
		conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return encoder.Encode(frame)
	}
	req, code, err := decodeRequest(line)
	if err != nil {
		send(problem(code, err.Error()))
		return
	}
	switch req.Op {
	case "token":
		send(d.sourceToken(req.Source, req.Params))
	case "events":
		d.streamEvents(req, send)
	default:
		frame := d.request(&req, input)
		if frame.Done {
			send(frame)
			return
		}
		if req.Op == "run" && send(Frame{Started: req.ID}) != nil {
			return
		}
		d.streamOutput(req, send)
	}
}

func (d *Daemon) streamEvents(req Request, send sender) {
	var cursor int64
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		d.mu.Lock()
		through := d.db.Last()
		d.mu.Unlock()
		for cursor < through {
			d.mu.Lock()
			batch := d.db.EventsAfter(cursor, through)
			d.mu.Unlock()
			if len(batch) == 0 {
				break
			}
			for _, entry := range batch {
				cursor = entry.Sequence
				if req.On != "" && !match.Type(req.On, store.Decode[event.Event](string(entry.Body)).Type) {
					continue
				}
				if send(Frame{Value: entry.Body}) != nil {
					return
				}
			}
		}
		if !req.Follow {
			send(Frame{Done: true})
			return
		}
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			if send(Frame{}) != nil {
				return
			}
		}
	}
}

type logStream struct {
	path   string
	offset int64
	stderr bool
}

func (log *logStream) read(buf []byte, send sender) error {
	file, err := os.Open(log.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	for {
		n, err := file.ReadAt(buf, log.offset)
		if n > 0 {
			log.offset += int64(n)
			chunk := Frame{Out: buf[:n]}
			if log.stderr {
				chunk = Frame{Err: buf[:n]}
			}
			if err := send(chunk); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func (d *Daemon) streamOutput(req Request, send sender) {
	stdout := logStream{path: output(req.ID, "stdout")}
	stderr := logStream{path: output(req.ID, "stderr"), stderr: true}
	buf := make([]byte, 32<<10)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		d.mu.Lock()
		job := d.db.Job(req.ID)
		d.mu.Unlock()
		if err := stdout.read(buf, send); err != nil {
			return
		}
		if err := stderr.read(buf, send); err != nil {
			return
		}
		if req.Op == "log" || !job.Active() {
			send(runResult(job, req.Op))
			return
		}
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runResult(job run.Job, operation string) Frame {
	frame := reply(job)
	if operation != "log" {
		frame.Code = job.Exit()
	}
	frame.Message = strings.TrimSpace(job.Reason + " " + job.Detail)
	return frame
}

func (d *Daemon) sourceToken(source string, params map[string]string) Frame {
	d.mu.Lock()
	server := d.cfg.Server
	d.mu.Unlock()
	if server == "" || server == "local" {
		return problem(1, "source tokens require a hosted event server")
	}
	client := hosted.Client{Server: server, Token: config.Token()}
	token, err := client.SourceToken(d.ctx, source, params)
	if err != nil {
		return problem(1, err.Error())
	}
	return reply(token)
}
