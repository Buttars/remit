// Package herdr wraps the herdr CLI calls ai-ws needs.
package herdr

import (
	"encoding/json"
	"fmt"

	"github.com/Buttars/kybern/internal/run"
)

type Herdr struct {
	R run.Runner
}

type Agent struct {
	PaneID string `json:"pane_id"`
	TabID  string `json:"tab_id"`
	Agent  string `json:"agent"`
	Status string `json:"agent_status"`
}

// Idle reports whether the agent can take a prompt without interrupting a turn.
func (a Agent) Idle() bool { return a.Status == "idle" || a.Status == "done" }

func (h Herdr) out(args ...string) (string, error) {
	return h.R.Run(run.Cmd{Name: "herdr", Args: args})
}

func (h Herdr) decode(out string, v any, what string) error {
	var env struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return fmt.Errorf("herdr %s: %w", what, err)
	}
	if err := json.Unmarshal(env.Result, v); err != nil {
		return fmt.Errorf("herdr %s: %w", what, err)
	}
	return nil
}

type tab struct {
	ID    string `json:"tab_id"`
	Label string `json:"label"`
}

func (h Herdr) tabs() ([]tab, error) {
	out, err := h.out("tab", "list")
	if err != nil {
		return nil, err
	}
	var res struct {
		Tabs []tab `json:"tabs"`
	}
	if err := h.decode(out, &res, "tab list"); err != nil {
		return nil, err
	}
	return res.Tabs, nil
}

// Tabs maps every tab's label to its id, the first one's when several tabs
// share a label.
func (h Herdr) Tabs() (map[string]string, error) {
	all, err := h.tabs()
	if err != nil {
		return nil, err
	}
	tabs := map[string]string{}
	for _, t := range all {
		if _, dup := tabs[t.Label]; !dup {
			tabs[t.Label] = t.ID
		}
	}
	return tabs, nil
}

// TabIDs returns the id of every tab labelled label. herdr restores tabs
// after a reboot, so a relaunched agent's old tab can come back beside its
// new one.
func (h Herdr) TabIDs(label string) ([]string, error) {
	all, err := h.tabs()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, t := range all {
		if t.Label == label {
			ids = append(ids, t.ID)
		}
	}
	return ids, nil
}

// TabID returns the id of the tab labelled label, or "" when there is none.
func (h Herdr) TabID(label string) (string, error) {
	tabs, err := h.Tabs()
	return tabs[label], err
}

func (h Herdr) Agents() ([]Agent, error) {
	out, err := h.out("agent", "list")
	if err != nil {
		return nil, err
	}
	var res struct {
		Agents []Agent `json:"agents"`
	}
	if err := h.decode(out, &res, "agent list"); err != nil {
		return nil, err
	}
	return res.Agents, nil
}

// AgentInTab returns the agent running in tab, or nil.
func (h Herdr) AgentInTab(tab string) (*Agent, error) {
	agents, err := h.Agents()
	if err != nil {
		return nil, err
	}
	for i := range agents {
		if agents[i].TabID == tab {
			return &agents[i], nil
		}
	}
	return nil, nil
}

// Prompt submits text and fails unless the agent starts on it: herdr can
// report an agent idle before its TUI takes input, and without --wait a
// prompt sent then is accepted and silently dropped. blocked counts as
// started, since a permission prompt can be the turn's first state.
func (h Herdr) Prompt(pane, text string) error {
	_, err := h.out("agent", "prompt", pane, text, "--wait", "--until", "working", "--until", "blocked", "--timeout", "15000")
	return err
}

func (h Herdr) FocusAgent(pane string) error {
	_, err := h.out("agent", "focus", pane)
	return err
}

func (h Herdr) FocusTab(tab string) error {
	_, err := h.out("tab", "focus", tab)
	return err
}

func (h Herdr) CloseTab(tab string) error {
	_, err := h.out("tab", "close", tab)
	return err
}

// Notify shows a herdr notification. It is best effort: herdr may not be
// running, and every notification is also printed to stderr.
func (h Herdr) Notify(title, body, sound string) {
	_, _ = h.out("notification", "show", title, "--body", body, "--sound", sound)
}

// Where picks the herdr workspace a new tab opens in: the one labelled Label,
// created when missing, else the one with ID, else the focused one.
type Where struct {
	ID    string
	Label string
}

type workspace struct {
	ID      string `json:"workspace_id"`
	Label   string `json:"label"`
	Focused bool   `json:"focused"`
}

func (h Herdr) workspaces() ([]workspace, error) {
	out, err := h.out("workspace", "list")
	if err != nil {
		return nil, err
	}
	var res struct {
		Workspaces []workspace `json:"workspaces"`
	}
	if err := h.decode(out, &res, "workspace list"); err != nil {
		return nil, err
	}
	return res.Workspaces, nil
}

func focusArg(focus bool) string {
	if focus {
		return "--focus"
	}
	return "--no-focus"
}

// OpenAgentTab opens a tab labelled label in dir, in the herdr workspace where
// picks, and starts agent in it with env (KEY=VALUE) set.
func (h Herdr) OpenAgentTab(where Where, dir, label, agent string, env []string, focus bool) error {
	if where.Label != "" || where.ID == "" {
		all, err := h.workspaces()
		if err != nil {
			return err
		}
		where.ID = ""
		for _, w := range all {
			if where.Label != "" && w.Label == where.Label || where.Label == "" && w.Focused {
				where.ID = w.ID
				break
			}
		}
		if where.ID == "" && where.Label != "" {
			return h.createAgentWorkspace(where.Label, dir, label, agent, env, focus)
		}
	}
	args := []string{"tab", "create", "--workspace", where.ID, "--cwd", dir, "--label", label}
	for _, kv := range env {
		args = append(args, "--env", kv)
	}
	out, err := h.out(append(args, focusArg(focus))...)
	if err != nil {
		return err
	}
	var res struct {
		RootPane struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	if err := h.decode(out, &res, "tab create"); err != nil {
		return err
	}
	_, err = h.out("pane", "run", res.RootPane.ID, agent)
	return err
}

// createAgentWorkspace creates herdr workspace wsLabel and starts agent in the
// tab it comes with, which would otherwise be left as an idle shell.
func (h Herdr) createAgentWorkspace(wsLabel, dir, label, agent string, env []string, focus bool) error {
	args := []string{"workspace", "create", "--label", wsLabel, "--cwd", dir}
	for _, kv := range env {
		args = append(args, "--env", kv)
	}
	out, err := h.out(append(args, focusArg(focus))...)
	if err != nil {
		return err
	}
	var res struct {
		Tab struct {
			ID string `json:"tab_id"`
		} `json:"tab"`
		RootPane struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	if err := h.decode(out, &res, "workspace create"); err != nil {
		return err
	}
	if _, err := h.out("tab", "rename", res.Tab.ID, label); err != nil {
		return err
	}
	_, err = h.out("pane", "run", res.RootPane.ID, agent)
	return err
}
