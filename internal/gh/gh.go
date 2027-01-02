// Package gh wraps the GitHub CLI calls ai-ws needs.
package gh

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Buttars/kybern/internal/run"
)

// GH runs gh in Dir, which selects the repository, as the account Token
// belongs to (gh's active account when empty).
type GH struct {
	R     run.Runner
	Dir   string
	Token string
}

type Author struct {
	Login string `json:"login"`
}

type Review struct {
	Author      Author `json:"author"`
	Body        string `json:"body"`
	State       string `json:"state"`
	SubmittedAt string `json:"submittedAt"`
}

type Comment struct {
	Author    Author `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt"`
}

type Check struct {
	Name       string `json:"name"`
	Context    string `json:"context"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

type PR struct {
	Number            int       `json:"number"`
	URL               string    `json:"url"`
	State             string    `json:"state"`
	HeadRefOid        string    `json:"headRefOid"`
	Mergeable         string    `json:"mergeable"` // MERGEABLE, CONFLICTING, or UNKNOWN while GitHub computes it
	Reviews           []Review  `json:"reviews"`
	Comments          []Comment `json:"comments"`
	StatusCheckRollup []Check   `json:"statusCheckRollup"`
}

// InlineComment is a review comment on a line of the diff (REST shape).
type InlineComment struct {
	User      Author `json:"user"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

func (g GH) out(args ...string) (string, error) {
	c := run.Cmd{Dir: g.Dir, Name: "gh", Args: args}
	if g.Token != "" {
		c.Env = []string{"GH_TOKEN=" + g.Token, "GITHUB_TOKEN="}
	}
	return g.R.Run(c)
}

// PRForHead finds the PR for branch. An open one is ours whatever its head;
// a merged or closed one only counts when its head is commit, so a reused
// bookmark name never inherits an old PR.
func (g GH) PRForHead(branch, commit string) (*PR, error) {
	out, err := g.out("pr", "list", "--head", branch, "--state", "all", "--limit", "20",
		"--json", "number,url,state,headRefOid")
	if err != nil {
		return nil, err
	}
	var prs []PR
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	for i := range prs {
		if prs[i].State == "OPEN" {
			return &prs[i], nil
		}
	}
	for i := range prs {
		if prs[i].HeadRefOid == commit {
			return &prs[i], nil
		}
	}
	return nil, nil
}

// Create opens a PR for head against base titled title, or as gh titles it
// when title is empty, and returns it. The body lists the commits.
func (g GH) Create(head, base, title string) (*PR, error) {
	args := []string{"pr", "create", "--head", head, "--base", base}
	// --fill with --title keeps --fill's commit-list body; --fill-first
	// would replace it with the first commit's body.
	if title != "" {
		args = append(args, "--title", title)
	}
	out, err := g.out(append(args, "--fill")...)
	if err != nil {
		return nil, err
	}
	url := ""
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "http") {
			url = strings.TrimSpace(l)
		}
	}
	n, err := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])
	if url == "" || err != nil {
		return nil, fmt.Errorf("gh pr create: no PR URL in %q", out)
	}
	return &PR{Number: n, URL: url, State: "OPEN"}, nil
}

// View fetches a PR by number with its mergeability, reviews, comments and checks.
func (g GH) View(number int) (*PR, error) {
	out, err := g.out("pr", "view", strconv.Itoa(number),
		"--json", "number,url,state,headRefOid,mergeable,reviews,comments,statusCheckRollup")
	if err != nil {
		return nil, err
	}
	var pr PR
	if err := json.Unmarshal([]byte(out), &pr); err != nil {
		return nil, fmt.Errorf("gh pr view: %w", err)
	}
	return &pr, nil
}

// InlineComments fetches every page of a PR's line comments.
func (g GH) InlineComments(number int) ([]InlineComment, error) {
	out, err := g.out("api", "--paginate", "--slurp", fmt.Sprintf("repos/{owner}/{repo}/pulls/%d/comments", number))
	if err != nil {
		return nil, err
	}
	var pages [][]InlineComment
	if err := json.Unmarshal([]byte(out), &pages); err != nil {
		return nil, fmt.Errorf("gh api comments: %w", err)
	}
	var all []InlineComment
	for _, p := range pages {
		all = append(all, p...)
	}
	return all, nil
}

// CI summarizes the PR's checks: "fail: NAMES", "pending", "pass", or "-"
// when it has none.
func (pr PR) CI() string {
	if failing := pr.Failing(); len(failing) > 0 {
		return "fail: " + strings.Join(failing, ", ")
	}
	if len(pr.StatusCheckRollup) == 0 {
		return "-"
	}
	for _, c := range pr.StatusCheckRollup {
		result := c.Conclusion
		if result == "" {
			result = c.State
		}
		switch result {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		default:
			return "pending"
		}
	}
	return "pass"
}

// Failing lists the names of checks that failed.
func (pr PR) Failing() []string {
	seen := map[string]bool{}
	var names []string
	for _, c := range pr.StatusCheckRollup {
		result := c.Conclusion
		if result == "" {
			result = c.State
		}
		switch result {
		case "FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE":
			name := c.Name
			if name == "" {
				name = c.Context
			}
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}
