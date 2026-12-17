package event_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/schema"
)

func TestCatalog(t *testing.T) {
	c := jsonschema.NewCompiler()
	for _, file := range []string{"event.json", "trigger.json"} {
		b, err := schema.FS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err = json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		if err = c.AddResource(file, doc); err != nil {
			t.Fatal(err)
		}
		if _, err = c.Compile(file); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile("event.json")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(event.Catalog) || len(entries) != 21 {
		t.Fatal("catalog coverage", len(entries))
	}
	for _, entry := range entries {
		t.Run(entry.Name(), func(t *testing.T) {
			b, err := os.ReadFile("testdata/" + entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			var v any
			if err = json.Unmarshal(b, &v); err != nil {
				t.Fatal(err)
			}
			if err = s.Validate(v); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDecodeJSON(t *testing.T) {
	var body event.Data
	if err := event.DecodeJSON([]byte(`{"ticket":9007199254740993}`), &body); err != nil {
		t.Fatal(err)
	}
	if body["ticket"] != json.Number("9007199254740993") {
		t.Fatal(body)
	}
	for _, invalid := range []string{`{} {}`, `{} garbage`, `{"broken"`} {
		if event.DecodeJSON([]byte(invalid), &body) == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}
