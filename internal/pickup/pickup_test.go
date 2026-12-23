package pickup

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/td"
)

var now = time.Date(2026, 12, 5, 12, 0, 0, 0, time.Local)

var agents = []string{"build", "plan"}

func task(id string) td.Task {
	return td.Task{
		ID: id, Type: "task", Status: "open", Priority: "P2",
		Description: "goal", Acceptance: "- done",
		CreatedAt: "2026-12-01T00:00:00Z",
	}
}

func ids(ts []td.Task) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.ID)
	}
	return out
}

func TestEligibleConditions(t *testing.T) {
	tests := []struct {
		name string
		edit func(*td.Task)
		// deps maps x's dependencies to their status; "" leaves the task out
		// of td's list.
		deps map[string]string
		want bool
	}{
		{"open and specified", func(*td.Task) {}, nil, true},
		{"in progress", func(t *td.Task) { t.Status = "in_progress" }, nil, false},
		{"blocked", func(t *td.Task) { t.Status = "blocked" }, nil, false},
		{"in review", func(t *td.Task) { t.Status = "in_review" }, nil, false},
		{"closed", func(t *td.Task) { t.Status = "closed" }, nil, false},
		{"epic", func(t *td.Task) { t.Type = "epic" }, nil, false},
		{"no description", func(t *td.Task) { t.Description = "" }, nil, false},
		{"blank description", func(t *td.Task) { t.Description = " \n\t" }, nil, false},
		{"no acceptance", func(t *td.Task) { t.Acceptance = "" }, nil, false},
		{"plan task without acceptance", func(t *td.Task) {
			t.Acceptance, t.Labels = "", []string{"agent:plan"}
		}, nil, true},
		{"plan task without description", func(t *td.Task) {
			t.Description, t.Labels = "", []string{"agent:plan"}
		}, nil, false},
		{"held", func(t *td.Task) { t.Labels = []string{"x", Hold} }, nil, false},
		{"needs info", func(t *td.Task) { t.Labels = []string{NeedsInfo} }, nil, false},
		{"deferred to tomorrow", func(t *td.Task) { t.DeferUntil = "2026-12-06" }, nil, false},
		{"deferred until today", func(t *td.Task) { t.DeferUntil = "2026-12-05" }, nil, true},
		{"deferred in the past", func(t *td.Task) { t.DeferUntil = "2026-11-01" }, nil, true},
		{"has a bookmark", func(t *td.Task) { t.Labels = []string{"bookmark:b"} }, nil, false},
		{"other labels", func(t *td.Task) { t.Labels = []string{"pkgs/ai-ws", "holdout"} }, nil, true},
		{"dep in review", nil, map[string]string{"d": "in_review"}, true},
		{"dep closed", nil, map[string]string{"d": "closed"}, true},
		{"dep open", nil, map[string]string{"d": "open"}, false},
		{"dep in progress", nil, map[string]string{"d": "in_progress"}, false},
		{"dep missing", nil, map[string]string{"d": ""}, false},
		{"one dep of two unmet", nil, map[string]string{"d": "closed", "e": "open"}, false},
		{"plan dep in review", nil, map[string]string{"plan": "in_review"}, false},
		{"plan dep approved", nil, map[string]string{"plan": "closed"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := task("x")
			if tt.edit != nil {
				tt.edit(&x)
			}
			tasks := []td.Task{x}
			deps := map[string][]string{}
			for id, status := range tt.deps {
				deps["x"] = append(deps["x"], id)
				if status != "" {
					dep := td.Task{ID: id, Status: status}
					if id == "plan" {
						dep.Labels = []string{"agent:plan"}
					}
					tasks = append(tasks, dep)
				}
			}
			got := slices.Contains(ids(Eligible(tasks, deps, agents, now)), "x")
			if got != tt.want {
				t.Errorf("eligible = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBlockers(t *testing.T) {
	x := task("x")
	x.Labels = []string{Hold}
	x.DeferUntil = "2026-12-06"
	byID := ByID([]td.Task{
		{ID: "a", Status: "closed"}, {ID: "b", Status: "in_review"}, {ID: "c", Status: "blocked"},
	})
	got := Blockers(x, []string{"a", "b", "c", "d"}, byID, now)
	want := []string{"on hold", "deferred until 2026-12-06", "depends on c (blocked), d (missing)"}
	if !slices.Equal(got, want) {
		t.Fatalf("Blockers = %q, want %q", got, want)
	}
	if got := Blockers(task("x"), []string{"a", "b"}, byID, now); len(got) != 0 {
		t.Fatalf("Blockers = %q, want none", got)
	}
}

func TestBlockersWaitForPlanApproval(t *testing.T) {
	plan := func(id, status string, labels ...string) td.Task {
		return td.Task{ID: id, Type: "task", Status: status, Labels: labels}
	}
	epic := plan("epic", "in_review")
	epic.Type = "epic"
	byID := ByID([]td.Task{
		plan("reviewed", "in_review", "agent:plan"),
		plan("approved", "closed", "agent:plan"),
		plan("built", "in_review", "agent:build"),
		epic,
	})
	got := Blockers(task("x"), []string{"reviewed", "approved", "built", "epic"}, byID, now)
	want := []string{"depends on reviewed (plan in_review, needs approval), epic (plan in_review, needs approval)"}
	if !slices.Equal(got, want) {
		t.Fatalf("Blockers = %q, want %q", got, want)
	}
}

func TestEligibleOrder(t *testing.T) {
	at := func(id, prio, created string) td.Task {
		x := task(id)
		x.Priority, x.CreatedAt = prio, created
		return x
	}
	tasks := []td.Task{
		at("p2-new", "P2", "2026-12-03T00:00:00Z"),
		at("none", "", "2026-01-01T00:00:00Z"),
		at("p0", "P0", "2026-12-04T00:00:00Z"),
		// Earlier in UTC than p2-new despite the later-looking string.
		at("p2-old", "P2", "2026-12-03T01:00:00+05:00"),
		at("p1", "P1", "2026-12-05T00:00:00Z"),
	}
	want := []string{"p0", "p1", "p2-old", "p2-new", "none"}
	if got := ids(Eligible(tasks, nil, nil, now)); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestNeedsInfoActions(t *testing.T) {
	bare := task("bare")
	bare.Description, bare.Acceptance = "", ""
	noAC := task("no-ac")
	noAC.Acceptance = ""
	skipped := func(id string, edit func(*td.Task)) td.Task {
		x := task(id)
		x.Acceptance = ""
		edit(&x)
		return x
	}
	// An epic is validated against its acceptance criteria, so it is
	// labelled even while worked.
	epic := skipped("epic", func(t *td.Task) { t.Type, t.Status, t.Labels = "epic", "in_progress", []string{"bookmark:e"} })
	tasks := []td.Task{
		bare, noAC, epic, task("fine"),
		skipped("plan", func(t *td.Task) { t.Labels = []string{"agent:plan"} }),
		skipped("held", func(t *td.Task) { t.Labels = []string{Hold} }),
		skipped("worked", func(t *td.Task) { t.Labels = []string{"bookmark:b"} }),
		skipped("closed", func(t *td.Task) { t.Status = "closed" }),
		skipped("closed-epic", func(t *td.Task) { t.Type, t.Status = "epic", "closed" }),
	}

	got := NeedsInfoActions(tasks, agents)
	if len(got) != 3 || got[0].ID != "bare" || got[1].ID != "no-ac" || got[2].ID != "epic" || !got[0].Add || !got[1].Add || !got[2].Add {
		t.Fatalf("actions = %+v, want add on bare, no-ac and epic", got)
	}
	if !strings.Contains(got[0].Comment, "decide: add description and acceptance criteria") ||
		strings.Contains(got[1].Comment, "description") {
		t.Fatalf("comments don't name the missing fields: %q / %q", got[0].Comment, got[1].Comment)
	}
	if !strings.Contains(got[2].Comment, "decide: add acceptance criteria") || !strings.Contains(got[2].Comment, "validated") {
		t.Fatalf("epic comment = %q", got[2].Comment)
	}

	// After applying, the label is present: a second poll must do nothing.
	for i := range tasks[:3] {
		tasks[i].Labels = append(tasks[i].Labels, NeedsInfo)
	}
	if got := NeedsInfoActions(tasks, agents); len(got) != 0 {
		t.Fatalf("second poll = %+v, want no actions", got)
	}

	tasks[1].Acceptance = "- done"
	if got := NeedsInfoActions(tasks, agents); len(got) != 1 || got[0] != (Action{ID: "no-ac"}) {
		t.Fatalf("after filling in = %+v, want removal from no-ac", got)
	}
}

func TestApply(t *testing.T) {
	var calls []string
	var comments []td.Comment
	fail := ""
	r := run.Func(func(c run.Cmd) (string, error) {
		calls = append(calls, c.String())
		if fail != "" && strings.HasPrefix(c.String(), fail) {
			return "", errors.New("boom")
		}
		switch c.Args[0] {
		case "comments":
			data, err := json.Marshal(comments)
			return string(data), err
		case "comment":
			comments = append(comments, td.Comment{Text: c.Args[2], CreatedAt: time.Now().Format(time.RFC3339Nano)})
		}
		return "", nil
	})
	tdc := td.TD{R: r}
	actions := []Action{{ID: "a", Add: true, Comment: "hi"}, {ID: "b"}}

	if err := Apply(tdc, actions); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"td comments a --json",
		"td comment a hi",
		"td update a --add-label needs-info",
		"td update b --remove-label needs-info",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("calls = %q, want %q", calls, want)
	}

	// Stopped after the comment, before the label: the rerun labels the task
	// without commenting a second time.
	calls, comments, fail = nil, nil, "td update a"
	if err := Apply(tdc, actions); err == nil {
		t.Fatal("want the label failure returned")
	}
	calls, fail = nil, ""
	if err := Apply(tdc, actions); err != nil {
		t.Fatal(err)
	}
	want = []string{
		"td comments a --json",
		"td update a --add-label needs-info",
		"td update b --remove-label needs-info",
	}
	if !slices.Equal(calls, want) || len(comments) != 1 {
		t.Fatalf("rerun calls = %q, comments = %v, want the label added and one comment", calls, comments)
	}
}

func TestAgent(t *testing.T) {
	epic := task("e")
	epic.Type = "epic"
	labelled := task("l")
	labelled.Labels = []string{"hold", "agent:plan"}
	labelledEpic := epic
	labelledEpic.Labels = []string{"agent:build"}
	for _, c := range []struct {
		t    td.Task
		want string
	}{{task("t"), "build"}, {epic, "plan"}, {labelled, "plan"}, {labelledEpic, "build"}} {
		if got, _ := Agent(c.t); got != c.want {
			t.Errorf("Agent(%s %v) = %q, want %q", c.t.Type, c.t.Labels, got, c.want)
		}
	}
}

func TestMissingAgent(t *testing.T) {
	known := []string{"build", "plan"}
	with := func(labels ...string) td.Task {
		x := task("x")
		x.Labels = labels
		return x
	}
	for _, c := range []struct {
		t     td.Task
		known []string
		want  string
	}{
		{with(), nil, ""},
		{with("agent:plan"), known, ""},
		{with("agent:review"), known, "a configured agent in place of agent:review (configured: build, plan)"},
		{with("agent:plan"), nil, "a configured agent in place of agent:plan (none are configured)"},
		{with("agent:plan", "agent:build"), known, "a single agent: label in place of agent:plan, agent:build"},
	} {
		got := Missing(c.t, c.known)
		if c.want == "" && len(got) != 0 || c.want != "" && !slices.Equal(got, []string{c.want}) {
			t.Errorf("Missing(%v, %v) = %q, want %q", c.t.Labels, c.known, got, c.want)
		}
	}
	bad := with("agent:review")
	if got := ids(Eligible([]td.Task{bad, with("agent:plan")}, nil, known, now)); !slices.Equal(got, []string{"x"}) || Specified(bad, known) {
		t.Fatalf("Eligible = %v; an unknown agent must not be eligible", got)
	}
	acts := NeedsInfoActions([]td.Task{bad}, known)
	if len(acts) != 1 || !acts[0].Add || !strings.Contains(acts[0].Comment, "agent:review") {
		t.Fatalf("actions = %+v, want needs-info naming agent:review", acts)
	}
}
