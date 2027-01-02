package gh

import (
	"slices"
	"testing"

	"github.com/Buttars/kybern/internal/run"
)

func fixed(out string) run.Runner {
	return run.Func(func(run.Cmd) (string, error) { return out, nil })
}

func TestPRForHead(t *testing.T) {
	list := `[{"number":3,"state":"MERGED","headRefOid":"old"},{"number":9,"state":"CLOSED","headRefOid":"new"}]`
	tests := []struct {
		name, list, head string
		want             int
	}{
		{"open PR is ours whatever its head", `[{"number":5,"state":"OPEN","headRefOid":"x"}]` + "", "y", 5},
		{"old merged PR of a reused name ignored", `[{"number":3,"state":"MERGED","headRefOid":"old"}]`, "new", 0},
		{"merged or closed PR at our head counts", list, "new", 9},
		{"no PRs", `[]`, "new", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr, err := GH{R: fixed(tt.list)}.PRForHead("b", tt.head)
			if err != nil {
				t.Fatal(err)
			}
			got := 0
			if pr != nil {
				got = pr.Number
			}
			if got != tt.want {
				t.Fatalf("PR = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestFailing(t *testing.T) {
	pr := PR{StatusCheckRollup: []Check{
		{Name: "build", Conclusion: "FAILURE"},
		{Name: "build", Conclusion: "FAILURE"},
		{Name: "lint", Conclusion: "SUCCESS"},
		{Context: "ci/legacy", State: "ERROR"},
		{Name: "slow", Conclusion: ""},
	}}
	if got := pr.Failing(); !slices.Equal(got, []string{"build", "ci/legacy"}) {
		t.Fatalf("Failing = %v", got)
	}
}

func TestCreateParsesURL(t *testing.T) {
	pr, err := GH{R: fixed("Creating pull request for b into master\n\nhttps://github.com/o/r/pull/42\n")}.Create("b", "master", "t")
	if err != nil || pr.Number != 42 || pr.URL != "https://github.com/o/r/pull/42" {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
	if _, err := (GH{R: fixed("nothing useful\n")}).Create("b", "master", "t"); err == nil {
		t.Fatal("Create accepted output without a URL")
	}
}

func TestTokenSentWithEveryCall(t *testing.T) {
	var envs [][]string
	g := GH{Token: "secret", R: run.Func(func(c run.Cmd) (string, error) {
		envs = append(envs, c.Env)
		return `{"number":1,"state":"OPEN"}`, nil
	})}
	_, _ = g.View(1)
	_, _ = g.PRForHead("b", "c")
	for _, env := range envs {
		if !slices.Contains(env, "GH_TOKEN=secret") || !slices.Contains(env, "GITHUB_TOKEN=") {
			t.Fatalf("env = %v", env)
		}
	}
}
