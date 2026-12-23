package main

import (
	"fmt"
	"os"
)

// translate reads an ai-ws command line, the old grammar, as the remit one
// that replaces it, and says so on stderr. ai-ws stays for one release
// (ADR-0006). task is the task the old line named, which remit reads from
// the session instead.
func translate(args []string) (out []string, task string, err error) {
	if len(args) == 0 {
		return nil, "", usagef("no command given")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "-h", "--help", "help":
		out = append([]string{"help"}, rest...)
	case "task":
		out = append([]string{"run"}, rest...)
	case "land", "done", "pickup", "prune", "status", "doctor", "log", "watchd":
		out = args
	case "whoami":
		return nil, "", usagef("ai-ws whoami is removed: remit doctor shows the account this repo is handled as")
	case "session-exec":
		out = append([]string{"internal", "session-exec"}, rest...)
	case "tell":
		if len(rest) != 2 {
			return nil, "", usagef("usage: ai-ws tell NAME MESSAGE")
		}
		out = []string{"session", "tell", rest[0], "-m", rest[1]}
	case "reply":
		if len(rest) != 2 {
			return nil, "", usagef("usage: ai-ws reply PR MESSAGE")
		}
		out = []string{"task", "reply", "-m", rest[1], "--pr", rest[0]}
	case "validate":
		switch {
		case len(rest) == 3 && (rest[0] == "pass" || rest[0] == "fail" || rest[0] == "gap"):
			out, task = []string{"task", "verdict", rest[0], "-m", rest[2]}, rest[1]
		case len(rest) == 2 && rest[0] == "steered":
			out, task = []string{"task", "verdict", "steered"}, rest[1]
		default:
			return nil, "", usagef("usage: ai-ws validate pass|fail|gap ID TEXT | validate steered EPIC")
		}
	default:
		return nil, "", usagef("unknown command %q", cmd)
	}
	fmt.Fprintln(os.Stderr, "remit: ai-ws is deprecated; use: remit "+shellJoin(out))
	return out, task, nil
}
