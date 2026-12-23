package ws

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Buttars/kybern/internal/config"
	"github.com/Buttars/kybern/internal/pickup"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
)

// SessionCommand is the harness command (s.Harness) that starts a new
// session in the agent task t asks for (pickup.Agent), and the session Remit
// records for t before it starts: claude takes the ID Remit picks, while
// opencode's session-exec records the one it creates, leaving sess.ID empty.
// A default agent without settings for the harness leaves the command as it
// is; a named one is refused, as pickup.Missing refuses it.
func SessionCommand(s config.Settings, t td.Task) (cmd string, sess state.Session, err error) {
	h := s.Harness
	if missing := pickup.AgentMissing(t, s.Known()); missing != "" {
		return "", sess, fmt.Errorf("%s needs %s for %s", t.ID, missing, h)
	}
	name, _ := pickup.Agent(t)
	cmd = agentSession(s, name, t.ID)
	if h == "claude" {
		sess = state.Session{Harness: h, ID: NewSessionID()}
		cmd += " --session-id " + sess.ID
	}
	return cmd, sess, nil
}

// NewSessionID is the ID a new claude session is started with.
var NewSessionID = func() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// resumeFlag is how each harness that can resume a session is given its ID.
var resumeFlag = map[string]string{
	"claude":   "--resume",
	"opencode": "--session",
}

// ResumeCommand is what a new tab for task t runs to resume the session
// recorded for it, or "" when there is none to resume:
// none recorded, one recorded under another harness, or a harness that
// can't resume.
func (r *Repo) ResumeCommand(t td.Task) (string, error) {
	h := r.Settings.Harness
	flag := resumeFlag[h]
	if flag == "" {
		return "", nil
	}
	sess, err := r.Store.LoadSession(r.Root, t.ID)
	if err != nil || sess == nil || sess.Harness != h || sess.ID == "" {
		return "", err
	}
	name, _ := pickup.Agent(t)
	cmd := h
	for _, a := range r.Settings.Agents[name].Args {
		cmd += " " + quote(a)
	}
	return cmd + " " + flag + " " + quote(sess.ID), nil
}

// agentSession is the harness started in agent name, or as it is when name
// has no settings for it. With task set, an opencode session always goes
// through session-exec, so its ID is recorded under task.
func agentSession(s config.Settings, name, task string) string {
	a := s.Agents[name]
	cmd := s.Harness
	for _, arg := range a.Args {
		cmd += " " + quote(arg)
	}
	if a.Agent != "" || task != "" && s.Harness == "opencode" {
		exec := "remit internal session-exec "
		if task != "" {
			exec += "--record " + quote(task) + " "
		}
		cmd = exec + quote(a.Agent) + " -- " + cmd
	}
	return cmd
}

// quote makes s one word for the pane's shell, whatever shell that is: plain
// words pass through, anything else is single-quoted.
func quote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_=./:,@") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// NewOpencodeSession creates an opencode session in dir that runs in agent,
// opencode's default when agent is "", and returns its ID, for
// `opencode --session` to open. bin is the opencode command, so the session
// lands on the same service the TUI will use.
func NewOpencodeSession(r run.Runner, bin, agent, dir string) (string, error) {
	req := map[string]any{"location": map[string]string{"directory": dir}}
	if agent != "" {
		req["agent"] = agent
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	out, err := r.Run(run.Cmd{Dir: dir, Name: bin, Args: []string{"api", "post", "/api/session", "-d", string(body)}})
	if err != nil {
		return "", fmt.Errorf("creating an opencode session in agent %s: %w", agent, err)
	}
	var res struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Data.ID == "" {
		return "", fmt.Errorf("creating an opencode session in agent %s: unexpected reply %q", agent, strings.TrimSpace(out))
	}
	return res.Data.ID, nil
}

// RecordSession records sess as task's session, when its ID is known before
// it starts.
func (r *Repo) RecordSession(task string, sess state.Session) error {
	if sess.ID == "" {
		return nil
	}
	return r.Store.SaveSession(r.Root, task, sess)
}
