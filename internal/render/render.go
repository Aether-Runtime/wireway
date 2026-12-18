// Package render substitutes event values without evaluating their contents.
package render

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/Aether-Runtime/wireway/event"
)

var placeholder = regexp.MustCompile(`\{[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*\}`)
var unsafeChar = regexp.MustCompile(`[^a-z0-9._]+`)
var ErrBadDir = errors.New("bad_dir")
var ErrMissingField = errors.New("missing_field")
var ErrBadQuote = errors.New("placeholder_in_single_quotes")

type Context struct {
	Event                  event.Event
	Dir, Thread, ThreadDir string
}

func Names(s string) []string {
	all := placeholder.FindAllString(s, -1)
	for i, v := range all {
		all[i] = v[1 : len(v)-1]
	}
	return all
}

func (c Context) value(token string) (string, error) {
	k := token[1 : len(token)-1]
	switch k {
	case "dir":
		if c.Dir == "" {
			return "", ErrBadDir
		}
		return c.Dir, nil
	case "thread":
		if c.Thread == "" {
			return "", ErrMissingField
		}
		return c.Thread, nil
	case "thread.dir":
		if c.ThreadDir == "" {
			return "", ErrMissingField
		}
		return c.ThreadDir, nil
	}
	v, ok := c.Event.Get(k)
	if !ok {
		return "", ErrMissingField
	}
	if s, ok := v.(string); ok {
		if strings.ContainsRune(s, 0) {
			return "", ErrMissingField
		}
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func (c Context) Text(template string) (string, error) {
	return substitute(template, c.value)
}

func (c Context) Directory(template string) (string, error) {
	return substitute(template, func(token string) (string, error) {
		if token == "{thread.dir}" {
			return c.value(token)
		}
		return c.slug(token)
	})
}

func (c Context) slug(token string) (string, error) {
	value, err := c.value(token)
	if err != nil {
		return "", err
	}
	clean := unsafeChar.ReplaceAllString(strings.ToLower(value), "-")
	slug := strings.Trim(clean, ".-")
	if slug == "" {
		return "", ErrBadDir
	}
	return slug, nil
}

func substitute(template string, resolve func(string) (string, error)) (string, error) {
	var err error
	rendered := placeholder.ReplaceAllStringFunc(template, func(token string) string {
		if err != nil {
			return ""
		}
		var value string
		value, err = resolve(token)
		return value
	})
	return rendered, err
}

func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (c Context) Args(args []string) (string, error) {
	var parts []string
	for _, s := range args {
		v, err := c.Text(s)
		if err != nil {
			return "", err
		}
		parts = append(parts, Quote(v))
	}
	return strings.Join(parts, " "), nil
}
