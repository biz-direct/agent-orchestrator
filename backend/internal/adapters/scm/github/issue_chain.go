package github

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const chainIssueQuery = `query($owner:String!, $repo:String!, $number:Int!) {
  repository(owner:$owner, name:$repo) {
    issue(number:$number) {
      closed stateReason
      timelineItems(last:1, itemTypes:[CLOSED_EVENT]) {
        nodes { ... on ClosedEvent { closer { ... on PullRequest { url } ... on Commit { oid } } } }
      }
      blockedBy(first:100) { pageInfo { hasNextPage } nodes { number closed repository { nameWithOwner } } }
      blocking(first:100) { pageInfo { hasNextPage } nodes { number closed repository { nameWithOwner } } }
    }
  }
}`

type chainIssueConnection struct {
	PageInfo *struct{ HasNextPage bool }
	Nodes    []*struct {
		Number     int
		Closed     bool
		Repository struct{ NameWithOwner string }
	}
}

func (c chainIssueConnection) links() ([]domain.ChainIssueLink, error) {
	if c.PageInfo == nil || c.PageInfo.HasNextPage || c.Nodes == nil {
		return nil, errors.New("GitHub did not return a complete issue dependency list")
	}
	links := make([]domain.ChainIssueLink, 0, len(c.Nodes))
	for _, issue := range c.Nodes {
		if issue == nil || issue.Number <= 0 || issue.Repository.NameWithOwner == "" {
			return nil, errors.New("GitHub returned an unavailable issue dependency")
		}
		links = append(links, domain.ChainIssueLink{Repository: issue.Repository.NameWithOwner, Number: issue.Number, Closed: issue.Closed})
	}
	return links, nil
}

// IssueChainTicket reads GitHub’s close event and dependency edges.
func (p *Provider) IssueChainTicket(ctx context.Context, repository string, number int) (domain.ChainIssue, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || repo == "" || number <= 0 {
		return domain.ChainIssue{}, errors.New("invalid GitHub issue identity")
	}
	data, err := p.client.doGraphQL(ctx, chainIssueQuery, map[string]any{"owner": owner, "repo": repo, "number": number})
	if err != nil {
		return domain.ChainIssue{}, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return domain.ChainIssue{}, err
	}
	var result struct {
		Repository *struct {
			Issue *struct {
				Closed        bool
				StateReason   string
				TimelineItems struct {
					Nodes []struct {
						Closer struct {
							URL string
							OID string
						}
					}
				}
				BlockedBy chainIssueConnection
				Blocking  chainIssueConnection
			}
		}
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return domain.ChainIssue{}, err
	}
	if result.Repository == nil || result.Repository.Issue == nil {
		return domain.ChainIssue{}, ErrNotFound
	}
	i := result.Repository.Issue
	out := domain.ChainIssue{Closed: i.Closed, Cancelled: i.Closed && i.StateReason != "COMPLETED"}
	if i.Closed && len(i.TimelineItems.Nodes) != 0 {
		out.ClosingPR = i.TimelineItems.Nodes[0].Closer.URL
		out.ClosingSHA = i.TimelineItems.Nodes[0].Closer.OID
	}
	out.BlockedBy, err = i.BlockedBy.links()
	if err != nil {
		return domain.ChainIssue{}, err
	}
	out.Dependents, err = i.Blocking.links()
	return out, err
}
