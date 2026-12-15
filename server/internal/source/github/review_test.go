package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Aether-Runtime/wireway/event"
	ghsource "github.com/Aether-Runtime/wireway/source/github"
)

const submitted = `{
    "action":"submitted",
    "installation":{"id":42},
    "repository":{"full_name":"acme/web"},
    "pull_request":{"number":7},
    "review":{"id":9}
}`

func TestReviewPaginatesAndUsesOriginalLine(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/pulls/7/reviews/9/comments" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			json.NewEncoder(w).Encode(make([]ghsource.InlineComment, 100))
		case "2":
			json.NewEncoder(w).Encode([]ghsource.InlineComment{{Path: "old.go", Original: 15}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := API{Base: api.URL, Client: api.Client()}
	_, events, err := client.Normalize(context.Background(), "pull_request_review", []byte(submitted))
	if err != nil || len(events) != 1 {
		t.Fatalf("review: %v %v", events, err)
	}
	review := events[0].Data["review"].(event.Data)
	comments := review["comments"].([]event.Data)
	if len(comments) != 101 || comments[100]["line"] != 15 {
		t.Fatal("missing original review location")
	}
}

func TestReviewFailureDoesNotReturnPartialEvent(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()
	client := API{Base: api.URL, Client: api.Client()}
	_, events, err := client.Normalize(context.Background(), "pull_request_review", []byte(submitted))
	if err == nil || len(events) != 0 {
		t.Fatalf("expected API error, got %v %v", events, err)
	}
}
