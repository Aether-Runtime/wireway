package event

import (
	"encoding/json"
	"strings"

	"github.com/Aether-Runtime/wireway/schema"
)

type schemaNode struct {
	types      []string
	properties map[string]*schemaNode
	additional *schemaNode
	openObject bool
	items      *schemaNode
}

var eventSchemas = loadEventSchemas()

func loadEventSchemas() map[string]*schemaNode {
	raw, err := schema.FS.ReadFile("event.json")
	if err != nil {
		panic(err)
	}
	var doc struct {
		OneOf []map[string]any `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		panic(err)
	}
	out := make(map[string]*schemaNode, len(doc.OneOf))
	for _, variant := range doc.OneOf {
		node := parseSchemaNode(variant)
		kind := variantKind(variant)
		if kind != "" {
			out[kind] = node
		}
	}
	return out
}

func variantKind(variant map[string]any) string {
	props, _ := variant["properties"].(map[string]any)
	typeProp, _ := props["type"].(map[string]any)
	if c, ok := typeProp["const"].(string); ok && c != "" {
		return c
	}
	sourceProp, _ := props["source"].(map[string]any)
	if src, ok := sourceProp["const"].(string); ok && src == "webhook" {
		return "webhook.*"
	}
	return ""
}

func parseSchemaNode(raw map[string]any) *schemaNode {
	n := &schemaNode{}
	switch t := raw["type"].(type) {
	case string:
		n.types = []string{t}
	case []any:
		for _, v := range t {
			if s, ok := v.(string); ok {
				n.types = append(n.types, s)
			}
		}
	}
	if c, ok := raw["const"]; ok && len(n.types) == 0 {
		switch c.(type) {
		case string:
			n.types = []string{"string"}
		case bool:
			n.types = []string{"boolean"}
		case float64:
			n.types = []string{"number"}
		}
	}
	if props, ok := raw["properties"].(map[string]any); ok {
		n.properties = make(map[string]*schemaNode, len(props))
		for k, v := range props {
			if sub, ok := v.(map[string]any); ok {
				n.properties[k] = parseSchemaNode(sub)
			}
		}
	}
	if items, ok := raw["items"].(map[string]any); ok {
		n.items = parseSchemaNode(items)
	}
	switch add := raw["additionalProperties"].(type) {
	case map[string]any:
		n.additional = parseSchemaNode(add)
	case bool:
		n.openObject = add
	case nil:
		for _, t := range n.types {
			if t == "object" && len(n.properties) == 0 {
				n.openObject = true
			}
		}
	}
	return n
}

func (n *schemaNode) lookup(path string) *schemaNode {
	if n == nil || path == "" {
		return nil
	}
	parts := strings.Split(path, ".")
	cur := n
	for _, part := range parts {
		if cur == nil {
			return nil
		}
		if next, ok := cur.properties[part]; ok {
			cur = next
			continue
		}
		if cur.additional != nil {
			cur = cur.additional
			continue
		}
		if cur.openObject {
			return &schemaNode{types: []string{"any"}, openObject: true}
		}
		return nil
	}
	return cur
}

func lookupField(kind, path string) *schemaNode {
	root := eventSchemas[kind]
	if root == nil || path == "" {
		return nil
	}
	if node := root.lookup(path); node != nil {
		return node
	}
	if dataNode := root.properties["data"]; dataNode != nil {
		return dataNode.lookup(path)
	}
	return nil
}

// HasField reports whether path is a valid field on normalized event kind
// according to schema/event.json.
func HasField(kind, path string) bool {
	return lookupField(kind, path) != nil
}

// FieldTypes returns the scalar match types accepted by path on event kind
// ("string", "number", "boolean", "object", "array", or "any"). Array fields
// include their element types because match conditions test array membership.
func FieldTypes(kind, path string) ([]string, bool) {
	node := lookupField(kind, path)
	if node == nil {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		if t == "integer" {
			t = "number"
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, t := range node.types {
		add(t)
	}
	if node.items != nil {
		for _, t := range node.items.types {
			add(t)
		}
	}
	if len(out) == 0 {
		add("any")
	}
	return out, true
}
