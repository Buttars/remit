// Package identity works out which of the user's GitHub accounts a repo
// belongs to, from the repo's own jj configuration, and gets gh's token for it.
package identity

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
)

type Resolver struct {
	R     run.Runner
	Store state.Store
}

var (
	noreply  = regexp.MustCompile(`^\d+\+([A-Za-z0-9-]+)@users\.noreply\.github\.com$`)
	greeting = regexp.MustCompile(`Hi ([A-Za-z0-9-]+)!`)
)

// NoreplyLogin extracts the login from a GitHub noreply address
// (ID+LOGIN@users.noreply.github.com), or returns "".
func NoreplyLogin(email string) string {
	if m := noreply.FindStringSubmatch(strings.TrimSpace(email)); m != nil {
		return m[1]
	}
	return ""
}

// SSHTarget returns user@host (and port) to reach the SSH server behind a git
// remote URL, or "" for a remote that is not SSH.
func SSHTarget(remote string) (target, port string) {
	if strings.HasPrefix(remote, "ssh://") {
		u, err := url.Parse(remote)
		if err != nil || u.Hostname() == "" {
			return "", ""
		}
		user := "git"
		if u.User != nil && u.User.Username() != "" {
			user = u.User.Username()
		}
		return user + "@" + u.Hostname(), u.Port()
	}
	if strings.Contains(remote, "://") {
		return "", ""
	}
	// scp-like: [user@]host:path
	hostPart, _, ok := strings.Cut(remote, ":")
	if !ok || hostPart == "" || strings.Contains(hostPart, "/") {
		return "", ""
	}
	if !strings.Contains(hostPart, "@") {
		hostPart = "git@" + hostPart
	}
	return hostPart, ""
}

// Login resolves the GitHub account for the repo j runs in: pinned, the
// repo's adapter.github.login, when set, else the login in jj's noreply
// user.email, else the account the push remote's SSH key belongs to.
func (x Resolver) Login(j jj.JJ, pinned string) (string, error) {
	if pinned != "" {
		return pinned, nil
	}
	if l := NoreplyLogin(j.Config("user.email")); l != "" {
		return l, nil
	}
	remoteName := "origin"
	if _, r, err := j.Trunk(); err == nil {
		remoteName = r
	}
	remote, err := j.RemoteURL(remoteName)
	if err == nil {
		if l, err := x.sshLogin(remote); err == nil && l != "" {
			return l, nil
		}
	}
	return "", fmt.Errorf("can't tell which GitHub account %s uses; set it: remit config set adapter.github.login LOGIN, with --repo NAME for this repo only", j.Dir)
}

func (x Resolver) sshLogin(remote string) (string, error) {
	target, port := SSHTarget(remote)
	if target == "" {
		return "", nil
	}
	if l := x.Store.CachedLogin(remote); l != "" {
		return l, nil
	}
	args := []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}
	if port != "" {
		args = append(args, "-p", port)
	}
	// GitHub greets and then exits 1, so the exit status says nothing.
	out, _ := x.R.Run(run.Cmd{Name: "ssh", Args: append(args, target), MergeStderr: true})
	m := greeting.FindStringSubmatch(out)
	if m == nil {
		return "", nil
	}
	return m[1], x.Store.CacheLogin(remote, m[1])
}

// Token returns gh's stored token for login. Inherited GH_TOKEN/GITHUB_TOKEN
// are cleared, or gh would hand back that token whatever login is asked for.
func (x Resolver) Token(login string) (string, error) {
	out, err := x.R.Run(run.Cmd{
		Name: "gh",
		Args: []string{"auth", "token", "--hostname", "github.com", "--user", login},
		Env:  []string{"GH_TOKEN=", "GITHUB_TOKEN="},
	})
	token := strings.TrimSpace(out)
	if err != nil || token == "" {
		return "", fmt.Errorf("gh has no token for %s; run `gh auth login` for that account: %v", login, err)
	}
	return token, nil
}
