package ws_test

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/testrepo"
	"github.com/Buttars/kybern/internal/ws"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestRemoveKeepsUnsnapshottedWork(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Write("w1", "unsaved.txt", "draft\n")

	if err := e.Repo().Remove("w1"); !errors.Is(err, ws.ErrDirty) {
		t.Fatalf("err = %v, want ErrDirty", err)
	}
	if !exists(e.WS("w1") + "/unsaved.txt") {
		t.Fatal("unsaved file deleted")
	}
}

func TestRemoveStopsWhenForgetFails(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")
	e.Fail["workspace forget"] = true

	if err := e.Repo().Remove("w1"); err == nil {
		t.Fatal("Remove succeeded although forget failed")
	}
	if !exists(e.WS("w1")) {
		t.Fatal("directory deleted although forget failed")
	}
	if len(e.Called("herdr", "tab close")) != 0 {
		t.Fatal("tab closed although the workspace was kept")
	}
}

func TestRemoveCleanWorkspace(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.Tab("w1", "idle")

	if err := e.Repo().Remove("w1"); err != nil {
		t.Fatal(err)
	}
	if exists(e.WS("w1")) || len(e.Called("herdr", "tab close")) != 1 {
		t.Fatal("clean workspace not removed with its tab")
	}
}

func TestCloseTabClosesEveryTabWithItsLabel(t *testing.T) {
	e := testrepo.New(t)
	e.Tab("w1", "idle")
	e.RestoredTab("w1")

	if err := e.Repo().CloseTab("w1"); err != nil {
		t.Fatal(err)
	}
	if n := e.TabCount("w1"); n != 0 {
		t.Fatalf("%d tabs left, want 0", n)
	}
}

func TestRelaunchOverLeftoverTabLeavesOne(t *testing.T) {
	e := testrepo.New(t)
	e.Workspace("w1", "master", "w1.txt", "one\n")
	e.RestoredTab("w1")

	if err := e.Repo().Relaunch("td-1", "w1", "claude", "go", state.Session{}); err != nil {
		t.Fatal(err)
	}
	if n := e.TabCount("w1"); n != 1 || e.Restored["ai · proj-w1"] != 0 {
		t.Fatalf("%d tabs (%d restored), want only the new one", n, e.Restored["ai · proj-w1"])
	}
}

func TestCreateRegistersRepo(t *testing.T) {
	e := testrepo.New(t)
	repo := e.Repo()
	if err := repo.Create("w1", "", "claude"); err != nil {
		t.Fatal(err)
	}
	roots, err := e.Store.Repos()
	if err != nil || len(roots) != 1 || roots[0] != repo.Root {
		t.Fatalf("Repos = %v, %v; want [%s]", roots, err, repo.Root)
	}
}

func TestDeliver(t *testing.T) {
	e := testrepo.New(t)
	repo := e.Repo()
	queue := func(name, text string) {
		if err := e.Store.Enqueue(state.Message{Repo: repo.Root, Name: name, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	e.Tab("busy", "working")
	e.Tab("free", "idle")
	queue("busy", "for busy")
	queue("free", "first")
	queue("free", "second")
	queue("gone", "for gone")

	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	prompts := e.Called("herdr", "agent prompt")
	if len(prompts) != 1 || !strings.Contains(prompts[0], "first") || !strings.Contains(prompts[0], "second") {
		t.Fatalf("prompts = %v, want one prompt with both of the idle agent's messages", prompts)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "for gone") {
		t.Fatalf("notifications = %v, want the message for the missing agent", n)
	}
	var left []string
	msgs, _ := e.Store.Pending()
	for _, m := range msgs {
		left = append(left, m.Text)
	}
	if strings.Join(left, ",") != "for busy" {
		t.Fatalf("still queued = %v", left)
	}
}

func TestDeliverKeepsStalledPrompt(t *testing.T) {
	e := testrepo.New(t)
	repo := e.Repo()
	e.Tab("slow", "idle")
	if err := e.Store.Enqueue(state.Message{Repo: repo.Root, Name: "slow", Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	e.Fail["agent prompt"] = true
	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 {
		t.Fatalf("still queued = %v, want the stalled prompt kept", msgs)
	}
	delete(e.Fail, "agent prompt")
	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 0 {
		t.Fatalf("still queued = %v, want the retry delivered", msgs)
	}
}

func TestDeliverWaitsForAgentToStart(t *testing.T) {
	e := testrepo.New(t)
	repo := e.Repo()
	e.Tab("new", "")
	e.Tab("dead", "")
	for name, at := range map[string]time.Time{"new": time.Now(), "dead": time.Now().Add(-ws.AgentGrace - time.Minute)} {
		if err := e.Store.Enqueue(state.Message{Repo: repo.Root, Name: name, Text: "for " + name, Queued: at}); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.Deliver(e.Store, repo.Herdr); err != nil {
		t.Fatal(err)
	}
	if n := e.Called("herdr", "notification"); len(n) != 1 || !strings.Contains(n[0], "for dead") {
		t.Fatalf("notifications = %v, want only the message past the grace", n)
	}
	if msgs, _ := e.Store.Pending(); len(msgs) != 1 || msgs[0].Text != "for new" {
		t.Fatalf("still queued = %v", msgs)
	}
}

func TestSetPickupRegistersRepo(t *testing.T) {
	e := testrepo.New(t)
	repo := e.Repo()
	name, err := repo.SetPickup(true)
	if err != nil || name != "proj" {
		t.Fatalf("SetPickup = %q, %v", name, err)
	}
	if s := e.Repo(); !s.Settings.Pickup || s.ConfigName != "proj" {
		t.Fatalf("pickup not set for the repo: %+v", s.Settings)
	}
	if roots, _ := e.Store.Repos(); len(roots) != 1 {
		t.Fatalf("Repos = %v, want the repo registered for watchd", roots)
	}
	for range 2 { // turning it off twice is fine
		if _, err := repo.SetPickup(false); err != nil {
			t.Fatal(err)
		}
	}
	if e.Repo().Settings.Pickup {
		t.Fatal("pickup still on")
	}
}
