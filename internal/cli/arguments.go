package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Aether-Runtime/wireway/internal/daemon"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/render"
)

var errUsage = errors.New("invalid arguments")

type options struct {
	json        bool
	flags       map[string][]string
	words, args []string
}

func (o options) get(k string) string {
	v := o.flags[k]
	if len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func (o options) has(k string) bool { return len(o.flags[k]) != 0 }

func parse(argv []string) (options, error) {
	o := options{flags: map[string][]string{}}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			o.args = argv[i+1:]
			break
		}
		if a == "--json" {
			o.json = true
			continue
		}
		if a == "--help" || a == "--version" || !strings.HasPrefix(a, "--") {
			o.words = append(o.words, a)
			continue
		}
		k, val, ok := strings.Cut(a[2:], "=")
		switch k {
		case "static", "detach", "once", "active", "count", "follow", "no-auth", "poll-linear":
			val = "true"
		default:
			if !ok {
				i++
				if i == len(argv) || argv[i] == "--" {
					return o, fmt.Errorf("missing value for --%s", k)
				}
				val = argv[i]
			}
		}
		o.flags[k] = append(o.flags[k], val)
	}
	return o, nil
}

func abs(s string) string {
	if s == "" {
		return ""
	}
	p, _ := filepath.Abs(render.Expand(s))
	return p
}

var knownCommands = []string{
	"check", "add", "triggers", "run", "runs", "threads", "on", "subs", "status",
	"events", "daemon", "serve", "login", "connect", "hook", "token",
}

func knownCommand(name string) bool { return slices.Contains(knownCommands, name) }

var allowedFlags = map[string][]string{
	"run":      {"dir", "thread", "detach", "ensure"},
	"runs":     {"active", "count", "dir", "trigger", "since"},
	"threads":  {"active", "thread"},
	"on":       {"match", "once", "until", "since", "dir", "thread", "secret", "time"},
	"events":   {"on", "follow"},
	"triggers": {"event"},
	"check":    {"static"},
	"token":    {"repo"},
	"login":    {"server", "token"},
	"serve":    {"config", "listen", "public-url", "db", "token", "no-auth", "poll-github", "poll-linear"},
}

func (o options) validateFlags(command string) error {
	for name := range o.flags {
		if !slices.Contains(allowedFlags[command], name) {
			return fmt.Errorf("unexpected flag --%s", name)
		}
	}
	if len(o.args) > 0 && command != "run" && command != "on" {
		return errUsage
	}
	return nil
}

func (o options) request(command string, args []string) (daemon.Request, error) {
	req := daemon.Request{
		Op:     command,
		Parent: os.Getenv("WIREWAY_RUN"),
		Dir:    abs(o.get("dir")),
		Thread: o.get("thread"),
		Args:   o.args,
		Since:  o.get("since"),
	}
	switch command {
	case "run":
		return o.runRequest(req, args)
	case "on":
		return o.subscription(req, args)
	case "runs":
		req.Active = o.has("active")
		req.Count = o.has("count")
		req.Trigger = o.get("trigger")
		return action(req, args, "wait", "cancel", "log")
	case "threads":
		req.Active = o.has("active")
		if len(args) == 0 {
			return req, nil
		}
		if len(args) != 2 || (args[0] != "close" && args[0] != "reopen" && args[0] != "alias") {
			return req, errUsage
		}
		req.Op, req.ID = "thread_"+args[0], args[1]
		return req, nil
	case "events":
		req.On = o.get("on")
		req.Follow = o.has("follow")
		return action(req, args, "replay")
	case "subs":
		return action(req, args, "rm")
	case "triggers":
		return o.triggerRequest(req, args)
	case "status":
		return action(req, args)
	}
	return req, errUsage
}

func action(req daemon.Request, args []string, operations ...string) (daemon.Request, error) {
	if len(args) == 0 {
		return req, nil
	}
	if len(args) != 2 || !slices.Contains(operations, args[0]) {
		return req, errUsage
	}
	req.Op, req.ID = args[0], args[1]
	return req, nil
}

func (o options) runRequest(req daemon.Request, args []string) (daemon.Request, error) {
	if len(args) > 0 || len(req.Args) == 0 {
		return req, errUsage
	}
	if req.Dir == "" {
		dir, err := os.Getwd()
		if err != nil {
			return req, err
		}
		req.Dir = dir
	}
	req.Ensure = o.get("ensure")
	req.Detach = o.has("detach")
	if info, err := os.Stdout.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		req.Term = os.Getenv("TERM")
	}
	return req, nil
}

func (o options) triggerRequest(req daemon.Request, args []string) (daemon.Request, error) {
	if len(args) == 0 {
		return req, nil
	}
	if len(args) != 2 || args[0] != "test" || !o.has("event") {
		return req, errUsage
	}
	req.Op = "test"
	req.Trigger = args[1]
	req.ID = o.get("event")
	req.Event, _ = os.ReadFile(req.ID)
	return req, nil
}

func (o options) subscription(req daemon.Request, args []string) (daemon.Request, error) {
	if req.Parent == "" && req.Dir == "" {
		return req, errors.New("--dir required outside a run")
	}
	if len(args) != 1 || len(req.Args) == 0 {
		return req, errUsage
	}
	sub := daemon.Subscription{
		Type: args[0], Dir: req.Dir, Thread: req.Thread, Args: req.Args,
		Until: o.flags["until"], Secrets: o.flags["secret"],
		Time: o.get("time"), Once: o.has("once"),
		Match: map[string]any{},
	}
	for _, filter := range o.flags["match"] {
		key, value, found := strings.Cut(filter, "=")
		if !found || key == "" {
			return req, errors.New("expected key=value")
		}
		sub.Match[key] = match.Parse(value)
	}
	req.Sub = sub
	return req, nil
}
