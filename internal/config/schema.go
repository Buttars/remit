package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

type Kind int

const (
	String Kind = iota
	Bool
	Int
	Duration
	List
	// Table is an entry whose presence is the setting: an agent with no
	// settings of its own.
	Table
)

func (k Kind) String() string {
	return [...]string{"a string", "true or false", "a whole number", "a duration such as \"30s\"", "a list of strings", "a table"}[k]
}

type Key struct {
	Pattern      string
	Kind         Kind
	Global, Repo bool
	Default      any
	Note         string
	check        func(any) error
}

func (k *Key) at(repo string) bool {
	if repo == "" {
		return k.Global
	}
	return k.Repo
}

// Adapters are the adapters Remit knows for each seam. Until the adapter
// runner exists, only harness has a choice.
var Adapters = map[string][]string{
	"tasks":       {"td"},
	"multiplexer": {"herdr"},
	"forge":       {"github"},
	"harness":     {"claude", "opencode"},
	"environment": {"direnv", "devenv"},
}

func oneOf(what string, known ...string) func(any) error {
	return func(v any) error {
		s := v.(string)
		if slices.Contains(known, s) {
			return nil
		}
		if s == "" {
			return fmt.Errorf("selects no %s; it needs one of %s", what, strings.Join(known, ", "))
		}
		return fmt.Errorf("%q is not a %s Remit knows (%s)", s, what, strings.Join(known, ", "))
	}
}

func eachOf(what string, known ...string) func(any) error {
	one := oneOf(what, known...)
	return func(v any) error {
		for _, s := range v.([]string) {
			if err := one(s); err != nil {
				return err
			}
		}
		return nil
	}
}

func positive(v any) error {
	switch v := v.(type) {
	case int:
		if v <= 0 {
			return fmt.Errorf("%d is not positive", v)
		}
	case time.Duration:
		if v <= 0 {
			return fmt.Errorf("%s is not positive", formatDuration(v))
		}
	}
	return nil
}

func absolute(v any) error {
	if s := v.(string); !filepath.IsAbs(s) {
		return fmt.Errorf("%q is not an absolute path", s)
	}
	return nil
}

func adapterKey(seam string) Key {
	known := Adapters[seam]
	return Key{Pattern: "adapters." + seam, Kind: String, Global: true, Repo: true, Default: known[0], check: oneOf(seam+" adapter", known...)}
}

var schema = []Key{
	adapterKey("tasks"),
	adapterKey("multiplexer"),
	adapterKey("forge"),
	adapterKey("harness"),
	{Pattern: "adapters.environment", Kind: List, Global: true, Repo: true, Default: []string{"direnv", "devenv"},
		check: eachOf("environment adapter", Adapters["environment"]...)},
	{Pattern: "adapter.claude.agents.*", Kind: Table, Global: true},
	{Pattern: "adapter.claude.agents.*.args", Kind: List, Global: true},
	{Pattern: "adapter.opencode.agents.*", Kind: Table, Global: true},
	{Pattern: "adapter.opencode.agents.*.args", Kind: List, Global: true},
	{Pattern: "adapter.opencode.agents.*.agent", Kind: String, Global: true},
	{Pattern: "adapter.herdr.workspace", Kind: String, Global: true, Repo: true, Note: "the herdr workspace remit runs in, else the focused one"},
	{Pattern: "adapter.github.login", Kind: String, Global: true, Repo: true, Note: "resolved from a noreply user.email, then the push key's account"},
	{Pattern: "watchd.check-interval", Kind: Duration, Global: true, Default: 30 * time.Second, check: positive},
	{Pattern: "watchd.poll-interval", Kind: Duration, Global: true, Default: 120 * time.Second, check: positive},
	{Pattern: "land", Kind: String, Global: true, Repo: true, Default: "pr", check: oneOf("landing mode", "pr", "push")},
	{Pattern: "pickup", Kind: Bool, Global: true, Repo: true, Default: false},
	{Pattern: "max-sessions", Kind: Int, Global: true, Repo: true, Default: 2, check: positive},
	{Pattern: "path", Kind: String, Repo: true, check: absolute},
}

func match(pattern, key string) bool {
	p, k := strings.Split(pattern, "."), strings.Split(key, ".")
	if len(p) != len(k) {
		return false
	}
	for i := range p {
		if p[i] != "*" && p[i] != k[i] {
			return false
		}
	}
	return true
}

func find(key string) *Key {
	for i := range schema {
		if match(schema[i].Pattern, key) {
			return &schema[i]
		}
	}
	return nil
}

func Find(key string) *Key { return find(key) }

func (k *Key) convert(raw any) (any, error) {
	v, err := k.typed(raw)
	if err != nil {
		return nil, err
	}
	if k.check != nil {
		if err := k.check(v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

func (k *Key) typed(raw any) (any, error) {
	bad := fmt.Errorf("is %s, not %s", describe(raw), k.Kind)
	switch k.Kind {
	case String:
		if s, ok := raw.(string); ok {
			return s, nil
		}
	case Bool:
		if b, ok := raw.(bool); ok {
			return b, nil
		}
	case Int:
		if n, ok := raw.(int64); ok {
			return int(n), nil
		}
	case Duration:
		s, ok := raw.(string)
		if !ok {
			return nil, bad
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not %s", s, k.Kind)
		}
		return d, nil
	case List:
		list, ok := raw.([]any)
		if !ok {
			if s, ok := raw.([]string); ok {
				return s, nil
			}
			return nil, bad
		}
		out := make([]string, 0, len(list))
		for _, e := range list {
			s, ok := e.(string)
			if !ok {
				return nil, bad
			}
			out = append(out, s)
		}
		return out, nil
	case Table:
		if m, ok := raw.(map[string]any); ok && len(m) == 0 {
			return m, nil
		}
	}
	return nil, bad
}

func describe(raw any) string {
	switch raw.(type) {
	case string:
		return "a string"
	case bool:
		return "true or false"
	case int64:
		return "a number"
	case float64:
		return "a decimal number"
	case []any, []string, []map[string]any:
		return "a list"
	case map[string]any:
		return "a table"
	}
	return fmt.Sprintf("a %T", raw)
}

func (k *Key) Parse(text string) (any, error) {
	var raw any
	switch k.Kind {
	case String, Duration:
		raw = text
	case Bool:
		b, err := strconv.ParseBool(text)
		if err != nil {
			return nil, fmt.Errorf("%q is not %s", text, k.Kind)
		}
		raw = b
	case Int:
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not %s", text, k.Kind)
		}
		raw = n
	case List:
		if strings.HasPrefix(strings.TrimSpace(text), "[") {
			var doc struct{ V []any }
			if _, err := toml.Decode("V = "+text, &doc); err != nil {
				return nil, fmt.Errorf("%q is not a TOML list of strings", text)
			}
			raw = doc.V
		} else {
			list := []any{}
			for _, s := range strings.Split(text, ",") {
				if s = strings.TrimSpace(s); s != "" {
					list = append(list, s)
				}
			}
			raw = list
		}
	case Table:
		if text != "{}" {
			return nil, fmt.Errorf("%q is not {}: give the agent's settings as their own keys", text)
		}
		raw = map[string]any{}
	}
	v, err := k.convert(raw)
	if err != nil {
		return nil, err
	}
	// What is written: durations stay text, as a person writes them.
	switch k.Kind {
	case Duration:
		return text, nil
	case Int:
		return raw, nil
	}
	return v, nil
}

func Closest(key string, repo bool) string {
	ks := strings.Split(key, ".")
	best, dist := "", -1
	for _, k := range schema {
		if repo && !k.Repo || !repo && !k.Global {
			continue
		}
		ps := strings.Split(k.Pattern, ".")
		for i := range ps {
			if ps[i] == "*" {
				ps[i] = "NAME"
				if i < len(ks) {
					ps[i] = ks[i]
				}
			}
		}
		cand := strings.Join(ps, ".")
		if d := levenshtein(key, cand); dist < 0 || d < dist {
			best, dist = cand, d
		}
	}
	return best
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
