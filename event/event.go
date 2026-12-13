// Package event defines the wire format shared by hosts and event servers.
package event

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

type Actor struct {
	Name string `json:"name"`
	Self bool   `json:"self"`
}

type Data = map[string]any
type Event struct {
	ID      string    `json:"id"`
	Type    string    `json:"type"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
	Actor   Actor     `json:"actor"`
	Subject string    `json:"subject"`
	Repo    string    `json:"repo,omitempty"`
	Data    Data      `json:"data"`
}

type Message struct {
	Seq   int64           `json:"seq,omitempty"`
	Event json.RawMessage `json:"event,omitempty"`
	Gap   bool            `json:"gap,omitempty"`
}

func DecodeJSON(data []byte, dest any) error {
	if !json.Valid(data) {
		return errors.New("invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(dest)
}

func ID(prefix string) string { return prefix + "_" + ulid.Make().String() }

func New(kind, subject string, data Data) Event {
	source, _, _ := strings.Cut(kind, ".")
	return Event{ID: ID("evt"), Type: kind, Source: source, Subject: subject, At: time.Now().UTC(), Data: data}
}

func (e Event) Get(path string) (any, bool) {
	name, rest, nested := strings.Cut(path, ".")
	value, found := e.field(name)
	for nested && found {
		name, rest, nested = strings.Cut(rest, ".")
		object, _ := value.(Data)
		value, found = object[name]
	}
	return value, found && value != nil
}

func (e Event) field(name string) (any, bool) {
	switch name {
	case "id":
		return e.ID, true
	case "type":
		return e.Type, true
	case "source":
		return e.Source, true
	case "at":
		return e.At.UTC().Format(time.RFC3339Nano), true
	case "actor":
		return Data{"name": e.Actor.Name, "self": e.Actor.Self}, true
	case "subject":
		return e.Subject, true
	case "data":
		return e.Data, true
	case "repo":
		if e.Repo != "" {
			return e.Repo, true
		}
	}
	value, ok := e.Data[name]
	return value, ok
}

//go:embed testdata/*.json
var examples embed.FS

// Catalog includes one example of every normalized event shape.
var Catalog = func() map[string]Event {
	entries, _ := examples.ReadDir("testdata")
	result := map[string]Event{}
	for _, entry := range entries {
		b, _ := examples.ReadFile("testdata/" + entry.Name())
		var e Event
		if err := DecodeJSON(b, &e); err != nil {
			panic(err)
		}
		key := e.Type
		if e.Source == "webhook" {
			key = "webhook.*"
		}
		result[key] = e
	}
	return result
}()

func HasField(kind, path string) bool {
	e := Catalog[kind]
	p := strings.TrimPrefix(path, "data.")
	if e.Source == "webhook" && (strings.HasPrefix(p, "headers.") || strings.HasPrefix(p, "body.")) {
		return true
	}
	if strings.HasPrefix(kind, "wireway.run.") && p == "subscription" {
		return true
	}
	if kind == "schedule.fired" && path == "data.at" {
		return true
	}
	_, ok := e.Get(path)
	return ok
}
