package gh_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/testrepo"
)

// world is a GitHub repo the contract suite can push to: the fake in
// testrepo, or a sandbox repo through the real gh behind -tags contract.
type world interface {
	GH() gh.GH
	Base() string
	// Push pushes a new commit as branch and returns it.
	Push(t *testing.T, branch string) string
	Close(t *testing.T, number int)
}

func runContract(t *testing.T, w world) {
	g := w.GH()
	branch := fmt.Sprintf("remit-contract-%d", time.Now().UnixNano())
	head := w.Push(t, branch)

	if pr, err := g.PRForHead(branch, head); err != nil || pr != nil {
		t.Fatalf("PRForHead before create = %+v, %v", pr, err)
	}
	created, err := g.Create(branch, w.Base(), "remit contract "+branch)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			w.Close(t, created.Number)
		}
	})
	if created.Number == 0 || !strings.HasSuffix(created.URL, fmt.Sprintf("/pull/%d", created.Number)) {
		t.Fatalf("Create = %+v", created)
	}

	found, err := g.PRForHead(branch, head)
	if err != nil || found == nil || found.Number != created.Number || found.State != "OPEN" || found.HeadRefOid != head {
		t.Fatalf("PRForHead = %+v, %v", found, err)
	}
	pr, err := g.View(created.Number)
	if err != nil || pr.Number != created.Number || pr.URL != created.URL || pr.State != "OPEN" || pr.HeadRefOid != head || !slices.Contains([]string{"MERGEABLE", "CONFLICTING", "UNKNOWN"}, pr.Mergeable) {
		t.Fatalf("View = %+v, %v", pr, err)
	}
	inline, err := g.InlineComments(created.Number)
	if err != nil || len(inline) != 0 {
		t.Fatalf("InlineComments = %+v, %v", inline, err)
	}

	w.Close(t, created.Number)
	closed = true
	found, err = g.PRForHead(branch, head)
	if err != nil || found == nil || found.Number != created.Number || found.State != "CLOSED" {
		t.Fatalf("PRForHead after close = %+v, %v", found, err)
	}
}

type fakeWorld struct{ e *testrepo.Env }

func (f fakeWorld) GH() gh.GH    { return gh.GH{R: f.e.Runner(), Dir: f.e.Root} }
func (f fakeWorld) Base() string { return "master" }

func (f fakeWorld) Push(t *testing.T, branch string) string {
	f.e.Workspace(branch, "master", "contract.txt", branch+"\n")
	f.e.JJ("git", "push", "--remote", "origin", "-b", branch)
	return f.e.RemoteHead(branch)
}

func (f fakeWorld) Close(t *testing.T, number int) { f.e.PRs[number].State = "CLOSED" }

func TestContractFake(t *testing.T) {
	runContract(t, fakeWorld{e: testrepo.New(t)})
}
