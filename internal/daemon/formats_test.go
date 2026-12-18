package daemon

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aether-Runtime/wireway/internal/run"
)

// jsonKeys lists the JSON keys a type encodes to, nested keys as dotted
// paths. A field without a json tag fails the test: its key would be the Go
// field name, so renaming the field would change the format.
func jsonKeys(t *testing.T, typ reflect.Type, prefix string) []string {
	t.Helper()
	var keys []string
	for field := range typ.Fields() {
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		inner := field.Type
		if inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if field.Anonymous && name == "" && inner.Kind() == reflect.Struct {
			keys = append(keys, jsonKeys(t, inner, prefix)...)
			continue
		}
		if name == "" {
			t.Errorf("%s.%s has no json tag", typ, field.Name)
			name = field.Name
		}
		keys = append(keys, prefix+name)
		if inner.Kind() == reflect.Struct && inner != reflect.TypeFor[time.Time]() {
			keys = append(keys, jsonKeys(t, inner, prefix+name+".")...)
		}
	}
	return keys
}

func sortedKeys(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	keys := jsonKeys(t, typ, "")
	slices.Sort(keys)
	return keys
}

// TestSocketFormat pins the messages of the current socket protocol.
func TestSocketFormat(t *testing.T) {
	const pinned = 3
	request := []string{"active", "args", "count", "detach", "dir", "ensure", "event", "follow", "id", "on", "op", "params", "parent", "protocol", "since", "source", "sub", "sub.command", "sub.dir", "sub.id", "sub.identity", "sub.match", "sub.once", "sub.secrets", "sub.thread", "sub.time", "sub.type", "sub.until", "term", "thread", "trigger"}
	frame := []string{"code", "done", "error", "started", "stderr", "stdout", "value"}
	gotRequest, gotFrame := sortedKeys(t, reflect.TypeFor[Request]()), sortedKeys(t, reflect.TypeFor[Frame]())
	if Protocol != pinned || !slices.Equal(gotRequest, request) || !slices.Equal(gotFrame, frame) {
		t.Fatalf("socket messages changed: bump Protocol, then pin it and the new keys here\nprotocol %d\nrequest %q\nframe %q", Protocol, gotRequest, gotFrame)
	}
}

// TestJournalFormat pins the keys of the records the daemon stores. The
// journal loads them strictly, so adding a key is safe, but removing or
// renaming one makes rows written by earlier builds fail to load until a
// startup migration rewrites them (see upgradeSubscriptions).
func TestJournalFormat(t *testing.T) {
	job := []string{"args", "batch", "cause", "causes", "created", "cursor", "default", "depth", "detail", "dir", "ended", "event", "exit_code", "id", "lock", "pid", "ready_at", "reason", "root", "spec", "spec.debounce", "spec.dir", "spec.ensure", "spec.existing_thread", "spec.limits", "spec.limits.time", "spec.limits.turns", "spec.lock", "spec.match", "spec.name", "spec.on", "spec.on_busy", "spec.requires", "spec.run", "spec.schedule", "spec.schedule.at", "spec.schedule.cron", "spec.schedule.tz", "spec.thread", "started", "status", "subscription", "term", "thread", "thread_key", "trigger", "turn"}
	sub := []string{"command", "dir", "id", "identity", "match", "once", "secrets", "thread", "time", "type", "until"}
	gotJob, gotSub := sortedKeys(t, reflect.TypeFor[run.Job]()), sortedKeys(t, reflect.TypeFor[Subscription]())
	if !slices.Equal(gotJob, job) || !slices.Equal(gotSub, sub) {
		t.Fatalf("journal records changed: migrate existing rows if a key was removed or renamed, then pin the new keys here\njob %q\nsubscription %q", gotJob, gotSub)
	}
}

func TestDecodeRequest(t *testing.T) {
	var current bytes.Buffer
	if err := WriteRequest(&current, Request{Op: "runs", Active: true}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, line string
		code       int
		message    string
	}{
		{"current", current.String(), 0, ""},
		{"pre-protocol client", `{"Op":"status","ID":""}`, 75, "this wireway is older than the daemon (socket protocol 0, daemon 3)"},
		{"older client", `{"protocol":2,"op":"status"}`, 75, "this wireway is older than the daemon (socket protocol 2, daemon 3)"},
		{"newer client", `{"protocol":4,"op":"status"}`, 75, "the daemon is older than this wireway (socket protocol 4, daemon 3)"},
		{"unknown field", `{"protocol":3,"op":"status","bogus":true}`, 64, `unknown field "bogus"`},
		{"legacy subscription filter", `{"protocol":3,"op":"on","sub":{"pr":130}}`, 64, `unknown field "pr"`},
		{"not json", `{"protocol":`, 64, "invalid request"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req, code, err := decodeRequest([]byte(c.line))
			if code != c.code {
				t.Fatalf("code %d, want %d (%v)", code, c.code, err)
			}
			if c.message == "" {
				if err != nil || req.Op != "runs" || !req.Active || req.Protocol != Protocol {
					t.Fatalf("got %+v, %v", req, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.message) {
				t.Fatalf("error %v, want it to contain %q", err, c.message)
			}
		})
	}
}
