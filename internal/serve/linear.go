package serve

import (
	"cmp"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/Aether-Runtime/wireway/event"
)

type linearPerson struct{ ID, Name, Email string }

func (p linearPerson) identity() string {
	return cmp.Or(p.Email, p.Name)
}

type linearLabel struct{ ID, Name string }
type linearIssue struct {
	Identifier, Title, Description, Body string
	IssueID, UserID                      string
	Team                                 struct{ Key, Name string }
	Labels                               []linearLabel
	Assignee, User                       linearPerson
	State                                struct{ Type string }
	Issue                                struct{ Identifier, Title string }
}

type linearDelivery struct {
	Type, Action, OrganizationID, URL string
	Actor                             linearPerson
	Data                              linearIssue
	UpdatedFrom                       map[string]json.RawMessage
}

func normalizeLinear(body []byte, app string) (string, []event.Event, error) {
	var d linearDelivery
	if err := json.Unmarshal(body, &d); err != nil {
		return "", nil, err
	}
	events := d.events()
	actor := event.Actor{Name: d.Actor.identity(), Self: app != "" && d.Actor.ID == app}
	for i := range events {
		events[i].Actor = actor
	}
	scope := d.OrganizationID
	if scope == "" {
		scope = "default"
	}
	return scope, events, nil
}

func (d linearDelivery) events() []event.Event {
	switch {
	case d.Type == "Comment" && d.Action == "create":
		return []event.Event{d.comment()}
	case d.Type == "Issue" && d.Action == "create":
		return []event.Event{d.Data.event("created")}
	case d.Type == "Issue" && d.Action == "update":
		return d.changes()
	}
	return nil
}

func (d linearDelivery) comment() event.Event {
	i := d.Data
	key := cmp.Or(i.Issue.Identifier, linearIssueKey(d.URL), i.IssueID)
	author := cmp.Or(i.User.identity(), d.Actor.identity(), i.UserID)
	fields := event.Data{
		"identifier": key,
		"issue":      event.Data{"identifier": key, "title": i.Issue.Title},
		"comment":    event.Data{"body": i.Body, "author": author},
	}
	return event.New("linear.comment.created", "linear:"+key, fields)
}

func linearIssueKey(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	_, rest, _ := strings.Cut(u.Path, "/issue/")
	key, _, _ := strings.Cut(rest, "/")
	return key
}

func (i linearIssue) event(action string) event.Event {
	labels := make([]string, len(i.Labels))
	for index, label := range i.Labels {
		labels[index] = label.Name
	}
	team := i.Team.Key
	if team == "" {
		team = i.Team.Name
	}
	return event.New("linear.issue."+action, "linear:"+i.Identifier, event.Data{
		"identifier": i.Identifier, "title": i.Title,
		"description": i.Description, "team": team,
		"labels": labels, "assignee": i.Assignee.identity(),
	})
}

func (d linearDelivery) changes() []event.Event {
	events := d.newLabels()
	if _, changed := d.UpdatedFrom["assigneeId"]; changed {
		events = append(events, d.Data.event("assigned"))
	}
	state := d.Data.State.Type
	if _, changed := d.UpdatedFrom["stateId"]; changed && (state == "completed" || state == "canceled") {
		events = append(events, d.Data.event("closed"))
	}
	return events
}

func (d linearDelivery) newLabels() []event.Event {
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
		added := d.Data.event("labeled")
		added.Data["label"] = label.Name
		events = append(events, added)
	}
	return events
}
