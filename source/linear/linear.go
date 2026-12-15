// Package linear normalizes Linear webhook payloads into Wireway events.
package linear

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/Aether-Runtime/wireway/event"
)

type Person struct{ ID, Name, Email string }

func (p Person) Identity() string {
	return cmp.Or(p.Email, p.Name)
}

type Label struct{ ID, Name string }

type Issue struct {
	Identifier, Title, Description, Body string
	IssueID, UserID                      string
	Team                                 struct{ Key, Name string }
	Labels                               []Label
	Assignee, User                       Person
	State                                struct{ Type string }
	Issue                                struct{ Identifier, Title string }
}

type delivery struct {
	Type, Action, OrganizationID, URL string
	Actor                             Person
	Data                              Issue
	UpdatedFrom                       map[string]json.RawMessage
}

func Normalize(body []byte, app string) (string, []event.Event, error) {
	var d delivery
	if err := json.Unmarshal(body, &d); err != nil {
		return "", nil, err
	}
	events := d.events()
	actor := event.Actor{Name: d.Actor.Identity(), Self: app != "" && d.Actor.ID == app}
	for i := range events {
		events[i].Actor = actor
	}
	return d.OrganizationID, events, nil
}

func (d delivery) events() []event.Event {
	switch {
	case d.Type == "Comment" && d.Action == "create":
		return []event.Event{d.comment()}
	case d.Type == "Issue" && d.Action == "create":
		return []event.Event{d.Data.Event("created")}
	case d.Type == "Issue" && d.Action == "update":
		return d.changes()
	}
	return nil
}

func (d delivery) comment() event.Event {
	i := d.Data
	key := cmp.Or(i.Issue.Identifier, issueKey(d.URL), i.IssueID)
	author := cmp.Or(i.User.Identity(), d.Actor.Identity(), i.UserID)
	fields := event.Data{
		"identifier": key,
		"issue":      event.Data{"identifier": key, "title": i.Issue.Title},
		"comment":    event.Data{"body": i.Body, "author": author},
	}
	return event.New("linear.comment.created", "linear:"+key, fields)
}

func issueKey(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	_, rest, _ := strings.Cut(u.Path, "/issue/")
	key, _, _ := strings.Cut(rest, "/")
	return key
}

func (i Issue) Event(action string) event.Event {
	labels := make([]string, len(i.Labels))
	for index, label := range i.Labels {
		labels[index] = label.Name
	}
	team := cmp.Or(i.Team.Key, i.Team.Name)
	return event.New("linear.issue."+action, "linear:"+i.Identifier, event.Data{
		"identifier":  i.Identifier,
		"title":       i.Title,
		"description": i.Description,
		"team":        team,
		"labels":      labels,
		"assignee":    i.Assignee.Identity(),
	})
}

func (d delivery) changes() []event.Event {
	events := d.newLabels()
	if _, changed := d.UpdatedFrom["assigneeId"]; changed {
		events = append(events, d.Data.Event("assigned"))
	}
	state := d.Data.State.Type
	if _, changed := d.UpdatedFrom["stateId"]; changed && (state == "completed" || state == "canceled") {
		events = append(events, d.Data.Event("closed"))
	}
	return events
}

func (d delivery) newLabels() []event.Event {
	raw, changed := d.UpdatedFrom["labelIds"]
	if !changed {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil
	}
	previous := make(map[string]bool, len(ids))
	for _, id := range ids {
		previous[id] = true
	}
	var events []event.Event
	for _, label := range d.Data.Labels {
		if previous[label.ID] {
			continue
		}
		added := d.Data.Event("labeled")
		added.Data["label"] = label.Name
		events = append(events, added)
	}
	return events
}
