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

func TestSchemaHasFieldAndTypes(t *testing.T) {
	if !event.HasField("github.pull_request.opened", "number") || !event.HasField("github.pull_request.opened", "head.fork") {
		t.Fatal("expected PR fields")
	}
	if !event.HasField("wireway.run.finished", "subscription") || !event.HasField("schedule.fired", "data.at") {
		t.Fatal("expected optional schema fields")
	}
	if !event.HasField("webhook.*", "headers.x-sig") || !event.HasField("webhook.*", "body.nested.id") {
		t.Fatal("expected dynamic webhook subtrees")
	}
	if event.HasField("github.issue.labeled", "nonexistent") {
		t.Fatal("unexpected nonexistent field")
	}
	types, ok := event.FieldTypes("github.pull_request.opened", "number")
	if !ok || len(types) != 1 || types[0] != "number" {
		t.Fatalf("number types = %v, %v", types, ok)
	}
	types, ok = event.FieldTypes("github.pull_request.opened", "draft")
	if !ok || len(types) != 1 || types[0] != "boolean" {
		t.Fatalf("draft types = %v, %v", types, ok)
	}
	types, ok = event.FieldTypes("github.pull_request.opened", "labels")
	if !ok || len(types) < 2 {
		t.Fatalf("labels types should include array and string element type, got %v", types)
	}
	types, ok = event.FieldTypes("webhook.*", "body.anything")
	if !ok || types[0] != "any" {
		t.Fatalf("webhook body.* types = %v, %v", types, ok)
	}
}
