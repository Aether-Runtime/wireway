package cli

import (
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/serve"
)

const systemdUnit = `[Unit]
Description=Wireway daemon

[Service]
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
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
</dict>
</plist>`

func servicePath() string {
	if runtime.GOOS == "darwin" {
		return filepath.Join(os.Getenv("HOME"), "Library/LaunchAgents/org.wireway.daemon.plist")
	}
	return filepath.Join(filepath.Dir(check.ConfigDir()), "systemd/user/wireway.service")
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
	cfg, err := check.Read()
	if err != nil {
		return err
	}
	cfg.Path = os.Getenv("PATH")
	if cfg.Server == "" {
		fileCfg, _ := serve.LoadConfig("", false)
		if tok, _ := serve.ResolveGitHubTokenFor(fileCfg.GitHub.APIURL); tok != "" {
			cfg.Server = "local"
			if cfg.Identities["github"] == "" {
				if login := serve.ResolveGitHubLoginFor(fileCfg.GitHub.APIURL); login != "" {
					cfg.Identities["github"] = login
				}
			}
		}
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	if err := os.MkdirAll(check.ConfigDir()+"/triggers", 0700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(os.Getenv("HOME"), "wireway"), 0700)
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
	if err := prepareHost(); err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		plist := fmt.Sprintf(launchdPlist, html.EscapeString(exe))
		if err := check.Write(path, []byte(plist)); err != nil {
			return err
		}
		return bootstrapLaunchd(path)
	}
	if err := check.Write(path, []byte(fmt.Sprintf(systemdUnit, exe))); err != nil {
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
		err = runServiceCommand("launchctl", "bootout", launchDomain()+"/org.wireway.daemon")
	} else {
		err = runServiceCommand("systemctl", "--user", "disable", "--now", "wireway.service")
	}
	if err != nil {
		return err
	}
	return os.Remove(path)
}
