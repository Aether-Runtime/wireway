package daemon

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Aether-Runtime/wireway/event"
	"github.com/Aether-Runtime/wireway/internal/check"
	"github.com/Aether-Runtime/wireway/internal/match"
	"github.com/Aether-Runtime/wireway/internal/render"
	"github.com/Aether-Runtime/wireway/internal/run"
	"github.com/Aether-Runtime/wireway/internal/store"
	"github.com/Aether-Runtime/wireway/internal/trigger"
)

type Subscription struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Thread  string         `json:"thread"`
	Dir     string         `json:"dir"`
	Args    []string       `json:"command"`
	Match   map[string]any `json:"match"`
	PR      int            `json:"pr,omitempty"`
	Branch  string         `json:"branch,omitempty"`
	Issue   string         `json:"issue,omitempty"`
	Until   []string       `json:"until,omitempty"`
	Once    bool           `json:"once,omitempty"`
	Secrets []string       `json:"secrets,omitempty"`
	Time    string         `json:"time,omitempty"`
	Key     string         `json:"identity"`
}

func (s Subscription) matches(e event.Event, id string) bool {
	if !match.Filters(e, s.Match, id) {
		return false
	}
	m := map[string]any{}
	if s.PR > 0 {
		k := "number"
		if e.Type == "github.check.failed" {
			k = "pr"
		}
		m[k] = s.PR
	}
	if s.Branch != "" {
		k := "branch"
		if strings.HasPrefix(e.Type, "github.pull_request.") {
			k = "head.ref"
		}
		m[k] = s.Branch
	}
	if s.Issue != "" {
		k := "identifier"
		if e.Type == "linear.comment.created" {
			k = "issue.identifier"
		}
		m[k] = s.Issue
	}
	return match.Filters(e, m, id)
}

func (s Subscription) validate() error {
	if len(match.Types(s.Type)) == 0 || s.Type == "schedule" || len(s.Args) == 0 {
		return fmt.Errorf("invalid subscription")
	}
	for _, end := range s.Until {
		if len(match.Types(end)) == 0 {
			return fmt.Errorf("unknown event type %s", end)
		}
	}
	for _, condition := range s.Match {
		if err := match.Validate(condition); err != nil {
			return err
		}
	}
	if s.Time != "" && !trigger.ValidDuration(s.Time) {
		return fmt.Errorf("invalid time limit")
	}
	for _, name := range s.Secrets {
		if !trigger.Secret(name) {
			return fmt.Errorf("invalid secret name")
		}
	}
	return nil
}

func (s *Subscription) inherit(parent run.Job) error {
	if parent.Status != "running" {
		return fmt.Errorf("inactive parent")
	}
	s.Dir, s.Thread = parent.Dir, parent.Thread
	if repo := parent.Event().Repo; repo != "" {
		if value, ok := s.Match["repo"]; ok && value != repo {
			return fmt.Errorf("conflicting repo")
		}
		s.Match["repo"] = repo
	}
	for _, req := range parent.Spec.Requires {
		if name := req["secret"]; name != "" {
			s.Secrets = append(s.Secrets, name)
		}
	}
	if s.Time == "" {
		s.Time = parent.Spec.Limits.Time
	}
	return nil
}

func subscriptionKey(fields ...any) string {
	return fmt.Sprintf("%x", sha256.Sum256(store.JSON(fields)))
}

func (s Subscription) legacyKey() string {
	return subscriptionKey(s.Thread, s.Type, s.Match, s.PR, s.Branch, s.Issue, s.Args)
}

func (s *Subscription) setIdentity() {
	slices.Sort(s.Until)
	s.Until = slices.Compact(s.Until)
	s.Key = subscriptionKey(s.legacyKey(), s.Dir, s.Once, s.Until)
}

func (d *Daemon) upgradeSubscriptions() {
	for _, sub := range d.subs() {
		previous := sub.Key
		sub.setIdentity()
		if previous != sub.Key {
			d.db.RekeySubscription(sub.ID, sub.Key, store.JSON(sub))
			d.db.RekeyDeliveries(previous, sub.Key)
		}
	}
}

func (d *Daemon) scopeSubscription(s *Subscription, parentID string) (int64, error) {
	if s.Match == nil {
		s.Match = map[string]any{}
	}
	if parentID != "" {
		parent := d.db.Job(parentID)
		return parent.Cursor, s.inherit(parent)
	}
	if s.Dir == "" {
		return 0, fmt.Errorf("--dir required outside a run")
	}
	s.Thread = Thread(s.Thread)
	return d.db.Last(), nil
}

func (d *Daemon) sinceCursor(since string, defaultCursor int64) (int64, error) {
	switch {
	case since == "":
		return defaultCursor, nil
	case since == "now":
		return d.db.Last(), nil
	case strings.HasPrefix(since, "run_"):
		prior := d.db.Job(since)
		if prior.Start.IsZero() {
			return 0, fmt.Errorf("unknown run")
		}
		return prior.Cursor, nil
	default:
		at, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			return 0, err
		}
		return d.db.Before(at), nil
	}
}

func (d *Daemon) subscribe(s Subscription, parentID, since string) (string, error) {
	cursor, err := d.scopeSubscription(&s, parentID)
	if err != nil {
		return "", err
	}
	if err := s.validate(); err != nil {
		return "", err
	}
	s.Dir, _, err = render.Resolve(s.Dir, d.cfg.Roots)
	if err != nil {
		return "", err
	}
	s.setIdentity()
	if id := d.db.SubscriptionID(s.Key); id != "" {
		return id, nil
	}
	cursor, err = d.sinceCursor(since, cursor)
	if err != nil {
		return "", err
	}
	d.db.RekeyDeliveries(s.legacyKey(), s.Key)
	s.ID = event.ID("sub")
	d.db.SaveSubscription(s.ID, s.Key, store.JSON(s))
	d.catchUp(s, cursor)
	return s.ID, nil
}

func (d *Daemon) catchUp(s Subscription, cursor int64) {
	through := d.db.Last()
	for cursor < through {
		batch := d.db.EventsAfter(cursor, through)
		if len(batch) == 0 {
			return
		}
		for _, entry := range batch {
			cursor = entry.Sequence
			e := store.Decode[event.Event](string(entry.Body))
			if d.deliver(s, e, entry.Body, cursor) {
				return
			}
		}
	}
}

func (d *Daemon) subs() []Subscription {
	records := d.db.Subscriptions()
	result := make([]Subscription, 0, len(records))
	for _, record := range records {
		result = append(result, store.Decode[Subscription](record))
	}
	return result
}

func (s Subscription) endsWith(kind string) bool {
	for _, end := range s.Until {
		if match.Type(end, kind) {
			return true
		}
	}
	return false
}

func (s Subscription) job(e event.Event, raw []byte) run.Job {
	j := run.Job{
		Thread: s.Thread, Dir: s.Dir, Sub: s.ID,
		Cause: e.ID, Args: s.Args, Input: raw, Depth: depth(e),
	}
	for _, name := range s.Secrets {
		j.Spec.Requires = append(j.Spec.Requires, trigger.Requirement{"secret": name})
	}
	j.Spec.Limits.Time = s.Time
	return j
}

func (d *Daemon) deliver(s Subscription, e event.Event, raw []byte, seq int64) (expired bool) {
	if !s.matches(e, d.cfg.Identities[e.Source]) {
		return false
	}
	if s.endsWith(e.Type) {
		d.db.RemoveSubscription(s.ID)
		return true
	}
	if !match.Type(s.Type, e.Type) {
		return false
	}
	if !check.Exists(s.Dir) {
		d.db.RemoveSubscription(s.ID)
		return true
	}
	if d.db.ReserveDelivery(s.Key, e.ID) {
		job := s.job(e, raw)
		d.enqueue(&job, eventOrder(seq), "")
	}
	if s.Once {
		d.db.RemoveSubscription(s.ID)
	}
	return s.Once
}
