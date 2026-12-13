package render

import (
	"os"
	"path/filepath"
	"strings"
)

func Expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = os.Getenv("HOME") + p[1:]
	}
	return p
}

func Canonical(p string) (string, error) {
	p, err := filepath.Abs(Expand(p))
	if err != nil {
		return "", err
	}
	var rest []string
	for {
		_, err = os.Lstat(p)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) || filepath.Dir(p) == p {
			return "", ErrBadDir
		}
		rest = append(rest, filepath.Base(p))
		p = filepath.Dir(p)
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", ErrBadDir
	}
	for i := len(rest) - 1; i >= 0; i-- {
		p = filepath.Join(p, rest[i])
	}
	return p, nil
}

func Resolve(p string, roots []string) (string, string, error) {
	dir, err := Canonical(p)
	if err != nil {
		return "", "", ErrBadDir
	}
	for _, r := range roots {
		root, err := Canonical(r)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return dir, root, nil
		}
	}
	return "", "", ErrBadDir
}
