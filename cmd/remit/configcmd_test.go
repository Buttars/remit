package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, dir, file, content string) {
	t.Helper()
	p := filepath.Join(dir, "config", "remit", file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestConfigSetGetUnset(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, "config.toml", "land = \"push\"\n")
	if r := invokeIn(t, dir, "remit", "config", "get", "land"); r.code != 0 || r.stdout != "push\n" {
		t.Fatalf("get land = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "set", "max-sessions", "4"); r.code != 0 || !strings.Contains(r.stdout, "max-sessions = 4  # local.toml") {
		t.Fatalf("set = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "get", "max-sessions"); r.stdout != "4\n" {
		t.Fatalf("get after set = %+v", r)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config", "remit", "config.toml"))
	if err != nil || string(data) != "land = \"push\"\n" {
		t.Fatalf("config.toml = %q, %v; set must write only local.toml", data, err)
	}
	if r := invokeIn(t, dir, "remit", "config", "unset", "max-sessions"); r.code != 0 || !strings.Contains(r.stdout, "max-sessions = 2  # default") {
		t.Fatalf("unset = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "unset", "land"); r.code != 1 || !strings.Contains(r.stderr, "config.toml") {
		t.Fatalf("unset of config.toml's key = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "set", "max-sesions", "4"); r.code != 1 || !strings.Contains(r.stderr, "closest is max-sessions") {
		t.Fatalf("set of an unknown key = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "get", "adapter.herdr.workspace"); r.code != 0 || r.stdout != "" || !strings.Contains(r.stderr, "unset") {
		t.Fatalf("get of an unset key = %+v", r)
	}
}

func TestConfigRepoLayer(t *testing.T) {
	dir := t.TempDir()
	if r := invokeIn(t, dir, "remit", "config", "set", "land", "push", "--repo", "r"); r.code != 1 || !strings.Contains(r.stderr, "remit config set path") {
		t.Fatalf("set on an unregistered repo = %+v", r)
	}
	for _, args := range [][]string{{"set", "path", dir, "--repo", "r"}, {"set", "land", "push", "--repo", "r"}} {
		if r := invokeIn(t, dir, "remit", append([]string{"config"}, args...)...); r.code != 0 {
			t.Fatalf("config %v = %+v", args, r)
		}
	}
	if r := invokeIn(t, dir, "remit", "config", "get", "land", "--repo", "r"); r.stdout != "push\n" {
		t.Fatalf("get --repo = %+v", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "get", "land"); r.stdout != "pr\n" {
		t.Fatalf("global get = %+v", r)
	}
	r := invokeIn(t, dir, "remit", "config", "show", "--repo", "r", "--json")
	var shown struct {
		Repo     string
		Settings []struct{ Key, Layer string }
	}
	if err := json.Unmarshal([]byte(r.stdout), &shown); err != nil || shown.Repo != "r" {
		t.Fatalf("show --json = %+v, %v", r, err)
	}
	found := false
	for _, s := range shown.Settings {
		found = found || s.Key == "land" && s.Layer == "local.toml [repos.r]"
	}
	if !found {
		t.Fatalf("show --json lacks land from repos.r: %s", r.stdout)
	}
	if r := invokeIn(t, dir, "remit", "config", "get", "land", "--repo", "nope"); r.code != 1 || !strings.Contains(r.stderr, "no repo is registered as nope") {
		t.Fatalf("get --repo of an unknown repo = %+v", r)
	}
}

func TestConfigShowMarksOverrides(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, "config.toml", "land = \"push\"\n")
	writeConfig(t, dir, "local.toml", "land = \"pr\"\n")
	r := invokeIn(t, dir, "remit", "config", "show")
	if r.code != 0 || !strings.Contains(r.stdout, "land = pr") || !strings.Contains(r.stdout, "local.toml, overriding config.toml") {
		t.Fatalf("show = %+v", r)
	}
}

func TestBrokenConfigStopsCommands(t *testing.T) {
	dir := t.TempDir()
	writeConfig(t, dir, "config.toml", "land =\n")
	for _, args := range [][]string{{"log"}, {"status"}, {"prune"}, {"pickup", "on"}} {
		r := invokeIn(t, dir, "remit", args...)
		if r.code != 1 || !strings.Contains(r.stderr, "config.toml doesn't parse: line 1") || !strings.Contains(r.stderr, "run: remit doctor") {
			t.Errorf("%v = %+v, want refused naming remit doctor", args, r)
		}
	}
	r := invokeIn(t, dir, "remit", "config", "show")
	if r.code != 0 || !strings.Contains(r.stdout, "land = pr") || !strings.Contains(r.stderr, "doesn't parse") {
		t.Fatalf("config show = %+v, want it shown with a warning", r)
	}
	if r := invokeIn(t, dir, "remit", "config", "set", "pickup", "true"); r.code != 0 {
		t.Fatalf("config set under a broken config.toml = %+v", r)
	}
	// Doctor runs too, and refuses only for want of a repo here.
	if r := invokeIn(t, dir, "remit", "doctor"); strings.Contains(r.stderr, "run: remit doctor") {
		t.Fatalf("doctor = %+v, refused for the config", r)
	}
}
