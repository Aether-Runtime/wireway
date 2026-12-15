package render

import (
	"strings"
	"testing"

	"github.com/Aether-Runtime/wireway/event"
)

func TestContexts(t *testing.T) {
	for _, s := range []string{"echo '{body}'", "echo hi # {body}", "cat <<END\n{body}\nEND\n", "cat <<'END'\n{body}\nEND\n"} {
		if err := Validate(s); err != ErrBadQuote {
			t.Errorf("%q returned %v", s, err)
		}
	}
	c := Context{Event: event.New("webhook.x", "webhook:x", event.Data{"body": "$HOME ' ⌘", "v": []any{"ok", true}})}
	src, env, err := c.Shell("echo \"{body}\" {v}")
	if err != nil || len(env) != 1 || !strings.Contains(src, "'[\"ok\",true]'") {
		t.Fatal(src, env, err)
	}
}

func TestSlug(t *testing.T) {
	for k, want := range map[string]string{"a / b": "a-b", "..//..": "", "--Hello.": "hello", "a---b": "a-b"} {
		c := Context{Event: event.Event{Data: event.Data{"item": k}}}
		s, err := c.Directory("{item}")
		if s != want || (err == ErrBadDir) != (want == "") {
			t.Fatal(k, s, err)
		}
	}
}
