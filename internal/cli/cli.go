package cli

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/daemon"
	"github.com/Aether-Runtime/wireway/internal/serve"
)

var Version = "dev"

func versionString() string {
	if Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return Version
}

const usage = `wireway — run commands when events happen

  wireway check [--static] [file or directory ...]     wireway add FILE
  wireway triggers [test NAME --event FILE_OR_ID]
  wireway run [--dir D] [--ensure CMD] [--thread KEY] [--detach] -- COMMAND ...
  wireway runs [--active] [--count] [--trigger NAME] [--dir D] [--since TIME]
  wireway runs log|wait|cancel ID
  wireway threads [--active]                           wireway threads close|reopen|alias ID_OR_KEY [--thread T]
  wireway on TYPE [--match key=value] [--until TYPE] [--once] [--since TIME]
           [--secret NAME] [--time D] [--dir D] [--thread KEY] -- COMMAND ...
  wireway subs [rm ID]                               wireway status
  wireway events [--on TYPE] [--follow]              wireway events replay|schema ID_OR_TYPE
  wireway daemon [install|uninstall]
  wireway serve [--config PATH] [--listen ADDR] [--public-url URL] [--db PATH]
                [--token TOKEN] [--no-auth] [--poll-github QUERY] [--poll-linear]
  wireway serve credentials [--config PATH] [--db PATH]
  wireway login [--server URL] [--token TOKEN]
  wireway connect github|linear
  wireway hook create NAME                           wireway hook github OWNER/REPO
  wireway token github [--repo OWNER/NAME]           wireway version

Use --json before the command separator for machine-readable output.`

func Main(argv []string) int {
	opt, err := parse(argv)
	if err != nil {
		return opt.fail(64, err)
	}
	if len(opt.words) == 0 || slices.Contains(opt.words, "--help") || slices.Contains(opt.words, "-h") {
		return opt.show(usage)
	}
	name, args := opt.words[0], opt.words[1:]
	switch name {
	case "help":
		return opt.show(usage)
	case "version", "-v", "--version":
		return opt.show(versionString())
	}
	if !knownCommand(name) {
		return opt.fail(64, fmt.Sprintf("unknown command %q\n\n%s", name, usage))
	}
	if err := opt.validateFlags(name); err != nil {
		return opt.fail(64, err)
	}
	switch name {
	case "daemon":
		return opt.daemon(args)
	case "serve":
		return opt.serve(args)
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

func serveConfigPath() string {
	return filepath.Join(config.ConfigDir(), "serve.toml")
}

func defaultServerDBPath() string {
	return filepath.Join(config.State(), "server.db")
}

type localSource struct{}

func (localSource) Fingerprint() string {
	path := serveConfigPath()
	h := sha256.New()
	info, err := os.Stat(path)
	if err != nil {
		fmt.Fprintf(h, "%q %v", path, err)
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	data, err := os.ReadFile(path)
	fmt.Fprintf(h, "%q %v %d %v ", path, info.Mode(), len(data), err)
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (localSource) Stream(ctx context.Context, after int64, onStatus func(error), emit func(event.Message) error) error {
	extraPath := ""
	if cfg, err := config.Read(); err == nil {
		extraPath = cfg.Path
	}
	srv, err := serve.OpenLocal(ctx, serveConfigPath(), defaultServerDBPath(), extraPath)
	if err != nil {
		return err
	}
	defer srv.Close()
	if onStatus != nil {
		srv.OnPollStatus(onStatus)
	}
	return srv.StreamLocal(ctx, after, emit)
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
	if err := daemon.Serve(ctx, localSource{}); err != nil {
		return o.fail(75, err)
	}
	return 0
}

func (o options) serve(args []string) int {
	cfgPath := o.get("config")
	if cfgPath == "" {
		cfgPath = serveConfigPath()
	}
	fileCfg, err := serve.LoadConfig(cfgPath, o.has("config"))
	if err != nil {
		return o.fail(1, err)
	}
	pick := func(flag, env, fromFile string) string {
		if v := o.get(flag); v != "" {
			return v
		}
		if v := os.Getenv(env); v != "" {
			return v
		}
		return fromFile
	}
	dbPath := pick("db", "WIREWAY_DB", fileCfg.DB)
	if dbPath == "" {
		dbPath = defaultServerDBPath()
	}
	noAuth := fileCfg.NoAuth || o.has("no-auth") || os.Getenv("WIREWAY_NO_AUTH") == "1" || strings.EqualFold(os.Getenv("WIREWAY_NO_AUTH"), "true")
	if len(args) == 1 && args[0] == "credentials" {
		creds, err := serve.ReadCredentials(context.Background(), serve.Options{
			DBPath:       dbPath,
			Token:        pick("token", "WIREWAY_TOKEN", ""),
			NoAuth:       noAuth,
			GitHubSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
			LinearSecret: os.Getenv("LINEAR_WEBHOOK_SECRET"),
		})
		if err != nil {
			return o.fail(1, err)
		}
		if o.json {
			return o.show(creds)
		}
		var lines []string
		if creds.Token != "" {
			lines = append(lines, "token: "+creds.Token)
		}
		if creds.GitHubSecret != "" {
			lines = append(lines, "github_webhook_secret: "+creds.GitHubSecret)
		}
		if creds.LinearSecret != "" {
			lines = append(lines, "linear_webhook_secret: "+creds.LinearSecret)
		}
		fmt.Println(strings.Join(lines, "\n"))
		return 0
	}
	if len(args) > 0 {
		return o.fail(64, usage)
	}
	var pollInterval time.Duration
	if fileCfg.GitHub.Interval != "" {
		d, err := time.ParseDuration(fileCfg.GitHub.Interval)
		if err != nil || d <= 0 {
			return o.fail(1, "invalid github.interval in serve config")
		}
		pollInterval = d
	}
	var linPollInterval time.Duration
	if fileCfg.Linear.Interval != "" {
		d, err := time.ParseDuration(fileCfg.Linear.Interval)
		if err != nil || d <= 0 {
			return o.fail(1, "invalid linear.interval in serve config")
		}
		linPollInterval = d
	}
	queries := fileCfg.GitHub.Queries
	if flagQueries := o.flags["poll-github"]; len(flagQueries) > 0 {
		queries = flagQueries
	}
	mode := fileCfg.GitHub.Mode
	if len(o.flags["poll-github"]) > 0 && mode == "" {
		mode = "poll"
	}
	linMode := fileCfg.Linear.Mode
	if o.has("poll-linear") && linMode == "" {
		linMode = "poll"
	}
	extraPath := ""
	if cfg, err := config.Read(); err == nil {
		extraPath = cfg.Path
	}
	ghToken, ghSource := serve.ResolveGitHubTokenFor(fileCfg.GitHub.APIURL, extraPath)
	linKey, linSource, err := serve.ResolveLinearAPIKeyFor(fileCfg.Linear.APIKeyFile)
	if err != nil {
		return o.fail(1, err)
	}
	opts := serve.Options{
		Listen:             pick("listen", "WIREWAY_LISTEN", fileCfg.Listen),
		PublicURL:          pick("public-url", "WIREWAY_PUBLIC_URL", fileCfg.PublicURL),
		DBPath:             dbPath,
		Token:              pick("token", "WIREWAY_TOKEN", ""),
		NoAuth:             noAuth,
		GitHubMode:         mode,
		GitHubEvents:       fileCfg.GitHub.Events,
		GitHubQueries:      queries,
		GitHubPollInterval: pollInterval,
		GitHubSecret:       os.Getenv("GITHUB_WEBHOOK_SECRET"),
		GitHubToken:        ghToken,
		GitHubTokenSource:  ghSource,
		GitHubBot:          pick("", "GITHUB_BOT", fileCfg.GitHub.Bot),
		GitHubBase:         fileCfg.GitHub.APIURL,
		LinearMode:         linMode,
		LinearEvents:       fileCfg.Linear.Events,
		LinearFilter:       fileCfg.Linear.Filter,
		LinearPollInterval: linPollInterval,
		LinearAPIKey:       linKey,
		LinearAPIKeySource: linSource,
		LinearBase:         fileCfg.Linear.APIURL,
		LinearSecret:       os.Getenv("LINEAR_WEBHOOK_SECRET"),
		LinearApp:          pick("", "LINEAR_APP_ID", fileCfg.Linear.AppID),
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := serve.Serve(ctx, opts); err != nil {
		return o.fail(1, err)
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
