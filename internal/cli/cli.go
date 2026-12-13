package cli

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"wireway/event"
	"wireway/internal/daemon"
)

const usage = `wireway — run commands when events happen

  wireway check [--static] [file or directory ...]     wireway add FILE
  wireway triggers [test NAME --event FILE_OR_ID]
  wireway run [--dir D] [--ensure CMD] [--thread KEY] [--detach] -- COMMAND ...
  wireway runs [--active] [--count] [--trigger NAME] [--dir D] [--since TIME]
  wireway runs log|wait|cancel ID
  wireway on TYPE [--match key=value] [--pr N] [--branch B] [--issue ID]
           [--until TYPE] [--once] [--since TIME] [--secret NAME] [--time D]
           [--dir D] [--thread KEY] -- COMMAND ...
  wireway subs [rm ID]                               wireway status
  wireway events [--on TYPE] [--follow]              wireway events replay|schema ID_OR_TYPE
  wireway daemon [install|uninstall]                  wireway login
  wireway connect github|linear                       wireway hook create NAME
  wireway token github [--repo OWNER/NAME]

Use --json before the command separator for machine-readable output.`

func Main(argv []string) int {
	opt, err := parse(argv)
	if err != nil {
		return opt.fail(64, err)
	}
	if len(opt.words) == 0 {
		return opt.show(usage)
	}
	name, args := opt.words[0], opt.words[1:]
	if err := opt.validateFlags(name); err != nil {
		return opt.fail(64, err)
	}
	switch name {
	case "help", "-h", "--help":
		return opt.show(usage)
	case "daemon":
		return opt.daemon(args)
	case "check":
		return opt.check(args, opt.has("static"))
	case "add":
		return opt.add(args)
	case "login", "connect", "hook", "token":
		return opt.remote(name, args)
	case "events":
		if len(args) == 2 && args[0] == "schema" {
			return opt.schema(args[1])
		}
	}
	request, err := opt.request(name, args)
	if err != nil {
		return opt.fail(64, err)
	}
	return opt.call(request)
}

func (o options) daemon(args []string) int {
	if len(args) == 1 && (args[0] == "install" || args[0] == "uninstall") {
		return o.service(args[0])
	}
	if len(args) > 0 {
		return o.fail(64, usage)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := daemon.Serve(ctx); err != nil {
		return o.fail(75, err)
	}
	return 0
}

func (o options) schema(kind string) int {
	key := kind
	if strings.HasPrefix(kind, "webhook.") {
		key = "webhook.*"
	}
	example, ok := event.Catalog[key]
	if !ok {
		return o.fail(64, "unknown event type")
	}
	if key == "webhook.*" {
		example.Type = kind
		example.Subject = "webhook:" + strings.TrimPrefix(kind, "webhook.")
	}
	return o.show(map[string]any{"fields": example.Data, "example": example})
}
