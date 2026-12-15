package github

import (
	"encoding/json"
	"regexp"

	"github.com/Aether-Runtime/wireway/event"
)

type user struct{ Login string }
type repo struct {
	ID   int64
	Full string `json:"full_name"`
	Fork bool
}

type ref struct {
	Ref, SHA string
	Repo     *repo
}

type label struct{ Name string }
type item struct {
	Number        int
	Title, Body   string
	URL           string `json:"html_url"`
	User          user
	Labels        []label
	Head, Base    ref
	Draft, Merged bool
	PullRequest   *json.RawMessage `json:"pull_request"`
}

func (i item) issueFields() event.Data {
	names := make([]string, len(i.Labels))
	for index, label := range i.Labels {
		names[index] = label.Name
	}
	return event.Data{
		"number": i.Number,
		"title":  i.Title,
		"body":   i.Body,
		"author": i.User.Login,
		"url":    i.URL,
		"labels": names,
	}
}

func (r *repo) isForkOf(base repo) bool {
	if r == nil || r.Fork {
		return true
	}
	if r.ID != 0 && base.ID != 0 && r.ID != base.ID {
		return true
	}
	return r.Full != "" && r.Full != base.Full
}

func (i item) prFields(base repo) event.Data {
	fields := i.issueFields()
	fields["head"] = event.Data{
		"ref":  i.Head.Ref,
		"sha":  i.Head.SHA,
		"fork": i.Head.Repo.isForkOf(base),
	}
	fields["branch"] = i.Head.Ref
	fields["pr"] = i.Number
	fields["base"] = i.Base.Ref
	fields["draft"] = i.Draft
	return fields
}

type delivery struct {
	Action       string
	Installation struct{ ID int64 }
	Repository   repo
	Sender       user
	Label        label
	Issue        item
	PR           item `json:"pull_request"`
	Comment      struct {
		Body string
		User user
	}
	Review struct {
		ID          int64
		Body, State string
		User        user
	}
	Suite struct {
		App        struct{ Name string }
		Conclusion string
		Branch     string `json:"head_branch"`
		SHA        string `json:"head_sha"`
		PRs        []item `json:"pull_requests"`
	} `json:"check_suite"`
}

var validRepo = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)

func ValidRepo(name string) bool { return validRepo.MatchString(name) }
