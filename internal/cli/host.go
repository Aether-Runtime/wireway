package cli

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/internal/config"
	"github.com/Aether-Runtime/wireway/internal/serve"
)

const systemdUnit = `[Unit]
Description=Wireway daemon

[Service]
Environment="PATH=%s"
ExecStart=%q daemon
Restart=on-failure

[Install]
WantedBy=default.target
`

const launchdPlist = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
    <key>Label</key><string>org.wireway.daemon</string>
    <key>ProgramArguments</key>
    <array><string>%s</string><string>daemon</string></array>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key><string>%s</string>
    </dict>
    <key>StandardErrorPath</key><string>%s</string>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
</dict>
</plist>`

func servicePath() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents/org.wireway.daemon.plist")
	}
	return filepath.Join(filepath.Dir(config.ConfigDir()), "systemd/user/wireway.service")
}

func (o options) service(action string) int {
	path := servicePath()
	var err error
	if action == "install" {
		err = install(path)
	} else {
		err = uninstall(path)
	}
	if err != nil {
		return o.fail(1, err)
	}
	return o.show(path)
}

func prepareHost() error {
	cfg, err := config.Read()
	if err != nil {
		return err
	}
	cfg.Path = os.Getenv("PATH")
	if cfg.Server == "" {
		fileCfg, _ := serve.LoadConfig(serveConfigPath(), false)
		if tok, _ := serve.ResolveGitHubTokenFor(fileCfg.GitHub.APIURL, cfg.Path); tok != "" {
			cfg.Server = "local"
			if cfg.Identities["github"] == "" {
				if login := serve.ResolveGitHubLoginFor(fileCfg.GitHub.APIURL, cfg.Path); login != "" {
					cfg.Identities["github"] = login
				}
			}
		}
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	if err := os.MkdirAll(config.ConfigDir()+"/triggers", 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(config.State(), 0700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(os.Getenv("HOME"), "wireway"), 0700)
}

// stableExecutable returns a non-versioned PATH entry (such as
// /opt/homebrew/bin/wireway) when it points to the same binary as exe, so
// package-manager upgrades do not break an installed launchd/systemd unit.
func stableExecutable(exe string) string {
	exeInfo, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	base := filepath.Base(exe)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		cand := filepath.Join(dir, base)
		if candInfo, err := os.Stat(cand); err == nil && os.SameFile(exeInfo, candInfo) {
			return cand
		}
	}
	return exe
}

func runServiceCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func launchDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func install(path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe = stableExecutable(exe)
	if err := prepareHost(); err != nil {
		return err
	}
	envPath := os.Getenv("PATH")
	if runtime.GOOS == "darwin" {
		logPath := filepath.Join(config.State(), "daemon.log")
		plist := fmt.Sprintf(launchdPlist, html.EscapeString(exe), html.EscapeString(envPath), html.EscapeString(logPath))
		if err := config.Write(path, []byte(plist)); err != nil {
			return err
		}
		return bootstrapLaunchd(path)
	}
	escapedPath := strings.ReplaceAll(envPath, `"`, `\"`)
	if err := config.Write(path, []byte(fmt.Sprintf(systemdUnit, escapedPath, exe))); err != nil {
		return err
	}
	if err := runServiceCommand("systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	return runServiceCommand("systemctl", "--user", "enable", "--now", "wireway.service")
}

func bootstrapLaunchd(path string) error {
	target := launchDomain() + "/org.wireway.daemon"
	if exec.Command("launchctl", "bootout", target).Run() == nil {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if exec.Command("launchctl", "print", target).Run() != nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	var out []byte
	var err error
	for range 15 {
		out, err = exec.Command("launchctl", "bootstrap", launchDomain(), path).CombinedOutput()
		if err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	os.Stderr.Write(out)
	return err
}

func uninstall(path string) error {
	var err error
	if runtime.GOOS == "darwin" {
		_ = exec.Command("launchctl", "bootout", launchDomain()+"/org.wireway.daemon").Run()
	} else {
		err = runServiceCommand("systemctl", "--user", "disable", "--now", "wireway.service")
	}
	rmErr := os.Remove(path)
	if rmErr != nil && !os.IsNotExist(rmErr) {
		return rmErr
	}
	return err
}
