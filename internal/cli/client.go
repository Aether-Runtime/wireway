package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/daemon"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
)

func (o options) fail(code int, msg any) int {
	if msg == errUsage {
		msg = usage
	}
	if o.json {
		json.NewEncoder(os.Stderr).Encode(map[string]any{"error": fmt.Sprint(msg), "code": code})
	} else {
		fmt.Fprintln(os.Stderr, msg)
	}
	return code
}

func (o options) show(v any) int {
	if !o.json {
		if s, ok := v.(string); ok {
			fmt.Println(s)
			return 0
		}
	}
	enc := json.NewEncoder(os.Stdout)
	if !o.json {
		enc.SetIndent("", "  ")
	}
	enc.Encode(v)
	return 0
}

func dialDaemon() (net.Conn, error) {
	return net.DialTimeout("unix", config.Socket(), 3*time.Second)
}

func sendDaemon(req daemon.Request, timeout time.Duration) (daemon.Frame, error) {
	conn, err := dialDaemon()
	if err != nil {
		return daemon.Frame{}, err
	}
	defer conn.Close()
	if timeout > 0 {
		conn.SetDeadline(time.Now().Add(timeout))
	}
	if err := daemon.WriteRequest(conn, req); err != nil {
		return daemon.Frame{}, err
	}
	var ack daemon.Frame
	if err := json.NewDecoder(conn).Decode(&ack); err != nil {
		return daemon.Frame{}, err
	}
	return ack, nil
}

func (o options) call(req daemon.Request) int {
	conn, err := dialDaemon()
	if err != nil {
		return o.fail(75, "daemon unavailable: "+err.Error()+" (run wireway daemon install or wireway daemon)")
	}
	defer conn.Close()
	if err := daemon.WriteRequest(conn, req); err != nil {
		return o.fail(75, err)
	}
	if req.Op == "run" && !req.Detach {
		go forwardInput(conn.(*net.UnixConn))
	}
	decoder := json.NewDecoder(conn)
	for {
		var frame daemon.Frame
		if err := decoder.Decode(&frame); err != nil {
			return o.fail(75, "daemon disconnected")
		}
		if frame.Started != "" {
			stop := cancelOnSignal(frame.Started)
			defer stop()
		}
		o.printFrame(req, frame)
		if frame.Message != "" {
			return o.fail(frame.Code, frame.Message)
		}
		if frame.Done {
			return frame.Code
		}
	}
}

func forwardInput(conn *net.UnixConn) {
	defer conn.CloseWrite()
	io.Copy(conn, os.Stdin)
}

func cancelOnSignal(id string) func() {
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-done:
			return
		case <-signals:
			client, err := dialDaemon()
			if err != nil {
				return
			}
			defer client.Close()
			daemon.WriteRequest(client, daemon.Request{Op: "cancel", ID: id})
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}

func (o options) printFrame(req daemon.Request, frame daemon.Frame) {
	if o.json {
		if frame.Out != nil || frame.Err != nil {
			json.NewEncoder(os.Stdout).Encode(frame)
		}
		if frame.Value != nil {
			fmt.Println(string(frame.Value))
		}
		return
	}
	os.Stdout.Write(frame.Out)
	os.Stderr.Write(frame.Err)
	if frame.Value == nil {
		return
	}
	switch req.Op {
	case "events":
		fmt.Println(string(frame.Value))
	case "log":
		var job run.Job
		json.Unmarshal(frame.Value, &job)
		fmt.Fprintf(os.Stderr, "%s %s exit_code=%d\n", job.ID, job.Status, job.Code)
	case "run", "wait":
		if req.Detach {
			var id string
			if json.Unmarshal(frame.Value, &id) == nil {
				fmt.Println(id)
			}
		}
	case "runs":
		printHistory(frame.Value, req.Count)
	case "threads":
		printThreads(frame.Value)
	default:
		var result any
		event.DecodeJSON(frame.Value, &result)
		o.show(result)
	}
}

func printHistory(value json.RawMessage, count bool) {
	if count {
		fmt.Println(string(value))
		return
	}
	var jobs []run.Job
	json.Unmarshal(value, &jobs)
	for _, job := range jobs {
		reason := job.Reason
		if job.Detail != "" {
			if reason != "" {
				reason += " (" + job.Detail + ")"
			} else {
				reason = job.Detail
			}
		}
		fmt.Printf("%s  %-8s  %s  %s  %s  %s\n", job.ID, job.Status, job.Thread, job.Trigger, job.Dir, reason)
	}
}

func printThreads(value json.RawMessage) {
	var threads []store.Thread
	json.Unmarshal(value, &threads)
	for _, t := range threads {
		fmt.Printf("%s  %-6s  turns=%-3d  %s  %s  %s\n", t.ID, t.Status, t.Turn, t.Key, t.Trigger, t.Dir)
	}
}
