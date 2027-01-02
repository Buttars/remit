// Package jj wraps the jj CLI calls ai-ws needs.
package jj

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Buttars/kybern/internal/run"
)

// JJ runs jj in Dir, which selects the workspace.
type JJ struct {
	R   run.Runner
	Dir string
}

// In returns a client running in another workspace directory.
func (j JJ) In(dir string) JJ { return JJ{R: j.R, Dir: dir} }

// Quote makes a name safe to embed in a revset as a string literal.
func Quote(name string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name) + `"`
}

// Bookmark is the revset for the local bookmark named name.
func Bookmark(name string) string { return "bookmarks(exact:" + Quote(name) + ")" }

// WorkingCopy is the revset for workspace name's working-copy commit.
func WorkingCopy(name string) string { return Quote(name) + "@" }

func (j JJ) out(args ...string) (string, error) {
	return j.R.Run(run.Cmd{Dir: j.Dir, Name: "jj", Args: args})
}

func (j JJ) show(args ...string) error {
	_, err := j.R.Run(run.Cmd{Dir: j.Dir, Name: "jj", Args: args, Show: true})
	return err
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// Revs lists the commit ids in revset without snapshotting the working copy.
func (j JJ) Revs(revset string) ([]string, error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "-r", revset, "-T", `commit_id ++ "\n"`)
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

// Changed lists which of files, paths from the repo root, differ between
// revisions from and to. A file present in only one of them differs. Run it
// from the workspace root: jj prints paths relative to the current directory.
func (j JJ) Changed(from, to string, files []string) ([]string, error) {
	args := []string{"diff", "--name-only", "--from", from, "--to", to, "--"}
	for _, f := range files {
		args = append(args, "root-file:"+Quote(f))
	}
	out, err := j.out(args...)
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

// Has reports whether revset is non-empty. An unresolvable revset (such as a
// bookmark that does not exist) is an error, not false.
func (j JJ) Has(revset string) (bool, error) {
	revs, err := j.Revs(revset)
	return len(revs) > 0, err
}

// BookmarkNames lists the local bookmarks on the commits in revset.
func (j JJ) BookmarkNames(revset string) ([]string, error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "-r", revset,
		"-T", `local_bookmarks.map(|b| b.name()).join("\n") ++ "\n"`)
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

// FirstConflict returns the change id of a commit in revset that brings in a
// conflict, with no conflicted ancestor, and the files conflicted there.
// change is "" when there is none; a conflict revset only inherits from an
// ancestor outside it does not count. Such a commit's parents have no
// conflict, so its diff holds every conflicted file.
func (j JJ) FirstConflict(revset string) (change string, files []string, err error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "--limit", "1",
		"-r", "roots(conflicts()) & ("+revset+")",
		"-T", `change_id.short() ++ "\n" ++ self.diff().files().filter(|f| f.target().conflict()).map(|f| f.path().display()).join("\n") ++ "\n"`)
	if err != nil {
		return "", nil, err
	}
	l := lines(out)
	if len(l) == 0 {
		return "", nil, nil
	}
	return l[0], l[1:], nil
}

// WorkspaceRoot returns the root of workspace name, or of the current one when
// name is empty.
func (j JJ) WorkspaceRoot(name string) (string, error) {
	args := []string{"workspace", "root"}
	if name != "" {
		args = append(args, "--name", name)
	}
	out, err := j.out(args...)
	return strings.TrimSpace(out), err
}

func (j JJ) WorkspaceNames() ([]string, error) {
	out, err := j.out("workspace", "list", "-T", `name ++ "\n"`)
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

// WorkspaceAdd adds workspace name in dir, its working copy on top of rev, or
// of the current working copy's parents when rev is empty.
func (j JJ) WorkspaceAdd(name, dir, rev string) error {
	args := []string{"workspace", "add", "--name", name}
	if rev != "" {
		args = append(args, "-r", rev)
	}
	return j.show(append(args, dir)...)
}

// BookmarkTaken reports whether name is used by a local or a remote bookmark.
func (j JJ) BookmarkTaken(name string) (bool, error) {
	out, err := j.out("bookmark", "list", "--all-remotes", "--ignore-working-copy", "-T", `name ++ "\n"`)
	if err != nil {
		return false, err
	}
	for _, l := range lines(out) {
		if l == name {
			return true, nil
		}
	}
	return false, nil
}

func (j JJ) WorkspaceForget(name string) error {
	return j.show("workspace", "forget", name)
}

// Snapshot records the working copy of the workspace in Dir. It fails on a
// stale workspace.
func (j JJ) Snapshot() error {
	_, err := j.out("util", "snapshot")
	return err
}

// UpdateStale brings the stale workspace in Dir up to date. Changes it had
// not snapshotted are not kept on disk: jj records them in a divergent copy of
// the working-copy commit and checks out a fresh one.
func (j JJ) UpdateStale() error {
	return j.show("workspace", "update-stale")
}

// ChangeID returns the change id of the single commit rev.
func (j JJ) ChangeID(rev string) (string, error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "-r", rev, "-T", "change_id")
	return strings.TrimSpace(out), err
}

// OldestSubject returns the first line of the description of the oldest
// commit in revset, or "" when revset is empty.
func (j JJ) OldestSubject(revset string) (string, error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "-r", revset, "-T", `description.first_line() ++ "\n"`)
	if err != nil {
		return "", err
	}
	subjects := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return strings.TrimSpace(subjects[len(subjects)-1]), nil
}

func (j JJ) Edit(rev string) error { return j.show("edit", rev) }

func (j JJ) Abandon(rev string) error { return j.show("abandon", rev) }

func (j JJ) Fetch() error {
	_, err := j.out("git", "fetch")
	return err
}

// OpHead returns the id of the latest operation.
func (j JJ) OpHead() (string, error) {
	out, err := j.out("op", "log", "--ignore-working-copy", "-n1", "--no-graph", "-T", "id")
	return strings.TrimSpace(out), err
}

// Mutate runs a jj command and returns the id of the operation it recorded,
// whose description starts with desc, so it can be reverted on its own later.
// It returns "" when the command recorded no such operation.
// The operation head alone won't do: an agent in another workspace may record
// operations of its own meanwhile.
func (j JJ) Mutate(desc string, args ...string) (string, error) {
	before, err := j.OpHead()
	if err != nil {
		return "", err
	}
	if err := j.show(args...); err != nil {
		return "", err
	}
	out, err := j.out("op", "log", "--ignore-working-copy", "--no-graph", "-n", "50",
		"-T", `id ++ "\t" ++ description ++ "\n"`)
	if err != nil {
		return "", err
	}
	for _, l := range lines(out) {
		id, d, _ := strings.Cut(l, "\t")
		if id == before {
			break
		}
		if strings.HasPrefix(d, desc) {
			return id, nil
		}
	}
	// Nothing changed (a rebase with nothing to move): nothing to revert.
	return "", nil
}

// OpRevert undoes one operation, leaving any later ones in place.
func (j JJ) OpRevert(op string) error {
	if op == "" {
		return nil
	}
	return j.show("op", "revert", op)
}

// Trunk returns the bookmark and remote trunk() resolves to.
func (j JJ) Trunk() (bookmark, remote string, err error) {
	out, err := j.out("log", "--no-graph", "--ignore-working-copy", "-r", "trunk()",
		"-T", `remote_bookmarks.filter(|r| r.remote() != "git").map(|r| r.name() ++ " " ++ r.remote()).join("\n") ++ "\n"`)
	if err != nil {
		return "", "", err
	}
	var found [][]string
	for _, l := range lines(out) {
		if f := strings.Fields(l); len(f) == 2 {
			found = append(found, f)
		}
	}
	if len(found) == 0 {
		return "", "", fmt.Errorf("trunk() has no remote bookmark")
	}
	// A bookmark whose PR was fast-forward merged sits on trunk() too, and may
	// sort ahead of trunk's own; picking it would land onto the merged bookmark.
	alias := j.Config(`revset-aliases."trunk()"`)
	for _, f := range found {
		if alias == f[0]+"@"+f[1] {
			return f[0], f[1], nil
		}
	}
	for _, name := range []string{"main", "master", "trunk"} {
		for _, f := range found {
			if f[0] == name {
				return f[0], f[1], nil
			}
		}
	}
	return found[0][0], found[0][1], nil
}

// Config returns a jj config value, or "" when unset.
func (j JJ) Config(key string) string {
	out, err := j.out("config", "get", key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (j JJ) ConfigList(scope, prefix string) (map[string]string, error) {
	out, err := j.out("config", "list", scope, "-T", `name ++ "\t" ++ value ++ "\n"`, prefix)
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, value, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if s, err := strconv.Unquote(value); err == nil && strings.HasPrefix(value, `"`) {
			value = s
		}
		keys[name] = value
	}
	return keys, nil
}

func (j JJ) BookmarkCreate(name, rev string) error {
	return j.show("bookmark", "create", name, "-r", rev)
}

// BookmarkSet moves bookmark name forward to rev; jj refuses a backwards move.
func (j JJ) BookmarkSet(name, rev string) error {
	return j.show("bookmark", "set", name, "-r", rev)
}

func (j JJ) BookmarkDelete(name string) error {
	return j.show("bookmark", "delete", "exact:"+name)
}

// BookmarkRemotes returns the git remotes that have bookmark name, tracked or
// not.
func (j JJ) BookmarkRemotes(name string) ([]string, error) {
	out, err := j.out("bookmark", "list", "--ignore-working-copy", "--all-remotes", "exact:"+name,
		"-T", `if(remote && remote != "git", remote ++ "\n")`)
	if err != nil {
		return nil, err
	}
	return lines(out), nil
}

func (j JJ) BookmarkTrack(name, remote string) error {
	_, err := j.out("bookmark", "track", "exact:"+name, "--remote", "exact:"+remote)
	return err
}

func (j JJ) Push(remote, bookmark string) error {
	return j.show("git", "push", "--remote", remote, "-b", "exact:"+bookmark)
}

// RemoteURL returns the URL of git remote name.
func (j JJ) RemoteURL(name string) (string, error) {
	out, err := j.out("git", "remote", "list")
	if err != nil {
		return "", err
	}
	for _, l := range lines(out) {
		if n, url, ok := strings.Cut(l, " "); ok && n == name {
			return strings.TrimSpace(url), nil
		}
	}
	return "", fmt.Errorf("no git remote %s", name)
}
