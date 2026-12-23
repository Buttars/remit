package identity

import (
	"slices"
	"strings"
	"testing"

	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
)

// repo fakes jj config and remotes, and counts ssh calls.
type repo struct {
	config map[string]string
	pinned string
	remote string
	greet  string
	ssh    int
	env    []string
}

func (f *repo) runner() run.Runner {
	return run.Func(func(c run.Cmd) (string, error) {
		switch c.Name {
		case "ssh":
			f.ssh++
			return f.greet, nil
		case "gh":
			f.env = c.Env
			return "tok\n", nil
		}
		switch {
		case c.Args[0] == "config":
			if v, ok := f.config[c.Args[2]]; ok {
				return v + "\n", nil
			}
			return "", errString("not found")
		case c.Args[0] == "log": // trunk()
			return "main origin\n", nil
		case slices.Equal(c.Args, []string{"git", "remote", "list"}):
			return "origin " + f.remote + "\n", nil
		}
		return "", errString("unexpected " + c.String())
	})
}

type errString string

func (e errString) Error() string { return string(e) }

func resolve(t *testing.T, f *repo) (string, error) {
	t.Helper()
	x := Resolver{R: f.runner(), Store: state.Store{Root: t.TempDir()}}
	return x.Login(jj.JJ{R: x.R, Dir: "/r"}, f.pinned)
}

func TestLoginPrecedence(t *testing.T) {
	sshRemote := "git@github.com-work:acme/app.git"
	tests := []struct {
		name string
		f    repo
		want string
	}{
		{"setting wins", repo{pinned: "pinned", config: map[string]string{"user.email": "1+mail@users.noreply.github.com"}, remote: sshRemote, greet: "Hi key!"}, "pinned"},
		{"noreply email", repo{config: map[string]string{"user.email": "1234+octocat@users.noreply.github.com"}, remote: sshRemote, greet: "Hi key!"}, "octocat"},
		{"ssh key when the email is not noreply", repo{config: map[string]string{"user.email": "someone@example.com"}, remote: sshRemote, greet: "Hi octocat! You've successfully authenticated, but GitHub does not provide shell access."}, "octocat"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolve(t, &tt.f)
			if err != nil || got != tt.want {
				t.Fatalf("Login = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestLoginUnresolvable(t *testing.T) {
	for _, remote := range []string{"https://github.com/o/r.git", "../remote.git"} {
		_, err := resolve(t, &repo{config: map[string]string{"user.email": "a@b.c"}, remote: remote})
		if err == nil || !strings.Contains(err.Error(), "remit config set adapter.github.login") {
			t.Fatalf("remote %s: err = %v, want a hint to set adapter.github.login", remote, err)
		}
	}
}

func TestSSHLoginCached(t *testing.T) {
	f := &repo{config: map[string]string{}, remote: "ssh://git@github.com:22/o/r.git", greet: "Hi someone!"}
	x := Resolver{R: f.runner(), Store: state.Store{Root: t.TempDir()}}
	for range 2 {
		if l, err := x.Login(jj.JJ{R: x.R, Dir: "/r"}, ""); err != nil || l != "someone" {
			t.Fatalf("Login = %q, %v", l, err)
		}
	}
	if f.ssh != 1 {
		t.Fatalf("ssh calls = %d, want 1 (cached)", f.ssh)
	}
}

func TestTokenClearsInheritedTokens(t *testing.T) {
	f := &repo{}
	tok, err := Resolver{R: f.runner()}.Token("me")
	if err != nil || tok != "tok" {
		t.Fatalf("Token = %q, %v", tok, err)
	}
	if !slices.Contains(f.env, "GH_TOKEN=") || !slices.Contains(f.env, "GITHUB_TOKEN=") {
		t.Fatalf("env = %v, want GH_TOKEN and GITHUB_TOKEN cleared", f.env)
	}
}

func TestSSHTarget(t *testing.T) {
	tests := map[string][2]string{
		"git@github.com-work:acme/app.git":   {"git@github.com-work", ""},
		"github.com:o/r.git":                 {"git@github.com", ""},
		"ssh://git@example.com:2222/o/r.git": {"git@example.com", "2222"},
		"https://github.com/o/r.git":         {"", ""},
		"../remote.git":                      {"", ""},
		"/abs/path/repo.git":                 {"", ""},
	}
	for in, want := range tests {
		target, port := SSHTarget(in)
		if target != want[0] || port != want[1] {
			t.Errorf("SSHTarget(%q) = %q, %q; want %q, %q", in, target, port, want[0], want[1])
		}
	}
}
