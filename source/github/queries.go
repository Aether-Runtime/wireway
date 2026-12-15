package github

import (
	"slices"
	"strings"
)

type PollQuery struct {
	IsIssue      bool
	IsPR         bool
	PersonalOnly bool
	Repos        []string
	Orgs         []string
	Labels       []string
}

func splitSearchTerms(q string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	for _, r := range q {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t' || r == '\n':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func ParsePollQuery(q string) PollQuery {
	var pq PollQuery
	for _, term := range splitSearchTerms(q) {
		if strings.HasPrefix(term, "-") {
			continue
		}
		key, val, ok := strings.Cut(term, ":")
		if !ok || val == "" {
			continue
		}
		key = strings.ToLower(key)
		valLower := strings.ToLower(val)
		switch key {
		case "is", "type":
			switch valLower {
			case "issue":
				pq.IsIssue = true
			case "pr":
				pq.IsPR = true
			}
		case "repo":
			pq.Repos = append(pq.Repos, valLower)
		case "org", "user":
			pq.Orgs = append(pq.Orgs, valLower)
		case "label":
			pq.Labels = append(pq.Labels, valLower)
		case "assignee", "author", "involves", "mentions", "commenter":
			pq.PersonalOnly = true
		}
	}
	return pq
}

func (q PollQuery) MatchesRepoScope(repo string, allowUnscoped bool) bool {
	if len(q.Repos) == 0 && len(q.Orgs) == 0 {
		return allowUnscoped
	}
	repoLower := strings.ToLower(repo)
	if slices.Contains(q.Repos, repoLower) {
		return true
	}
	owner, _, ok := strings.Cut(repoLower, "/")
	return ok && slices.Contains(q.Orgs, owner)
}

func (q PollQuery) coversIssueLabel(repo, label string) bool {
	if q.IsPR || q.PersonalOnly {
		return false
	}
	if !q.MatchesRepoScope(repo, false) {
		return false
	}
	if len(q.Labels) == 0 {
		return true
	}
	return slices.Contains(q.Labels, strings.ToLower(label))
}

func (q PollQuery) coversRepoPRs(repo string) bool {
	if q.IsIssue {
		return false
	}
	return q.MatchesRepoScope(repo, true)
}

// PollQueriesCoverIssue reports whether any GitHub search query in queries
// covers unassigned issues in repo carrying label.
func PollQueriesCoverIssue(queries []string, repo, label string) bool {
	for _, q := range queries {
		if ParsePollQuery(q).coversIssueLabel(repo, label) {
			return true
		}
	}
	return false
}

// PollQueriesCoverPRs reports whether any GitHub search query in queries
// covers pull requests in repo.
func PollQueriesCoverPRs(queries []string, repo string) bool {
	for _, q := range queries {
		if ParsePollQuery(q).coversRepoPRs(repo) {
			return true
		}
	}
	return false
}
