// Package config manages host configuration, XDG paths, tokens, and secrets.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func ValidSecret(s string) bool {
	return secretName.MatchString(s) && !strings.HasPrefix(s, "WIREWAY_")
}

type Config struct {
	Shell      string            `toml:"shell"`
	Path       string            `toml:"path"`
	Roots      []string          `toml:"roots"`
	Max        int               `toml:"max_runs"`
	Server     string            `toml:"server"`
	Identities map[string]string `toml:"identities"`
}

func xdg(key, def string) string {
	v := os.Getenv("XDG_" + key + "_HOME")
	if v == "" {
		v = filepath.Join(os.Getenv("HOME"), def)
	}
	return filepath.Join(v, "wireway")
}

func ConfigDir() string { return xdg("CONFIG", ".config") }

func State() string { return xdg("STATE", ".local/state") }

func Socket() string {
	if s := os.Getenv("WIREWAY_SOCKET"); s != "" {
		return s
	}
	return State() + "/wireway.sock"
}

func Read() (Config, error) {
	c := Config{
		Shell:      "/bin/sh",
		Roots:      []string{"~/wireway"},
		Max:        8,
		Identities: map[string]string{},
	}
	b, err := os.ReadFile(ConfigDir() + "/config.toml")
	if err == nil {
		err = toml.Unmarshal(b, &c)
	} else if os.IsNotExist(err) {
		err = nil
	}
	if err == nil && (c.Max < 1 || len(c.Roots) == 0) {
		err = fmt.Errorf("require max_runs > 0 and at least one root")
	}
	if s := os.Getenv("WIREWAY_SHELL"); s != "" {
		c.Shell = s
	}
	c.Server = strings.TrimRight(c.Server, "/")
	return c, err
}

func Write(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".wireway-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	cerr := f.Close()
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	return os.Rename(f.Name(), path)
}

func (c Config) Save() error {
	b, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	return Write(ConfigDir()+"/config.toml", b)
}

func (c Config) SetIdentity(source, name string) error {
	c.Identities[source] = name
	return c.Save()
}

func Token() string {
	if env := strings.TrimSpace(os.Getenv("WIREWAY_TOKEN")); env != "" {
		return env
	}
	b, _ := os.ReadFile(State() + "/token")
	return strings.TrimSpace(string(b))
}

func Secrets() (map[string]string, error) {
	v := map[string]string{}
	p := ConfigDir() + "/secrets.toml"
	stat, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return v, nil
	}
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("secrets.toml must be a regular file with mode 0600")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if err = toml.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("invalid secrets.toml")
	}
	for k := range v {
		if !ValidSecret(k) {
			return nil, fmt.Errorf("invalid secret name %s", k)
		}
	}
	return v, nil
}

func Exists(p string) bool {
	s, e := os.Stat(p)
	return e == nil && s.IsDir()
}

// EffectivePath returns c.Path with <ConfigDir>/bin prepended when that
// directory exists and is not already on PATH.
func (c Config) EffectivePath() string {
	bin := filepath.Join(ConfigDir(), "bin")
	if !Exists(bin) {
		return c.Path
	}
	for _, entry := range filepath.SplitList(c.Path) {
		if entry == bin {
			return c.Path
		}
	}
	if c.Path == "" {
		return bin
	}
	return bin + string(os.PathListSeparator) + c.Path
}
