// Package land moves a workspace bookmark onto trunk: rebase, then a PR (the
// default) or a direct push when the repo sets `land = "push"`.
package land

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Buttars/kybern/internal/gh"
	"github.com/Buttars/kybern/internal/identity"
	"github.com/Buttars/kybern/internal/jj"
	"github.com/Buttars/kybern/internal/run"
	"github.com/Buttars/kybern/internal/state"
	"github.com/Buttars/kybern/internal/td"
	"github.com/Buttars/kybern/internal/ws"
)

// Marker ends every PR reply an agent posts, so the watcher can tell the
// agent's own comments from a reviewer's.
const Marker = "<!-- ai-ws -->"

// ErrNotLanded means landing stopped for a reason already reported.
var ErrNotLanded = errors.New("not landed")

type Lander struct {
	Repo  *ws.Repo
	GH    gh.GH // runs in Repo.Root as Login
	Login string
}

// New builds a Lander acting as login, or as the repo's own GitHub account
// when login is empty.
func New(r run.Runner, repo *ws.Repo, login string) (*Lander, error) {
	x := identity.Resolver{R: r, Store: repo.Store}
	if login == "" {
		var err error
		if login, err = x.Login(repo.JJ, repo.Settings.GithubLogin); err != nil {
			return nil, err
		}
	}
	token, err := x.Token(login)
	if err != nil {
		return nil, err
	}
	return &Lander{Repo: repo, GH: gh.GH{R: r, Dir: repo.Root, Token: token}, Login: login}, nil
}

func (l *Lander) notify(name, body string) { l.Repo.Notify(name, body, "done") }
func (l *Lander) ask(name, body string)    { l.Repo.Notify(name, body, "request") }

func (l *Lander) tell(name, text string) {
	if err := l.Repo.Tell(name, text); err != nil {
		l.ask(name, "couldn't queue a message for the agent: "+err.Error())
	}
}

// userLands ends a refusal sent to a session: landing is the user's to retry.
const userLands = "Don't land it yourself: the user lands it with `remit land`."

// unapproved lists the tasks on bookmark NAME in this repo that are not
// closed. Tasks kept in another repo's td database (repo: labels) aren't
// visible here; the close hook checked those before queueing the landing.
func (l *Lander) unapproved(name string) ([]string, error) {
	r := l.Repo
	tasks, err := td.TD{R: r.JJ.R, Dir: r.Root}.WithLabel("bookmark:" + name)
	if err != nil {
		return nil, fmt.Errorf("reading the tasks on %s: %w", name, err)
	}
	var pending []string
	for _, t := range tasks {
		if repo := t.Label("repo"); repo != "" && repo != r.Name {
			continue
		}
		if t.Status != "closed" {
			pending = append(pending, t.ID)
		}
	}
	return pending, nil
}

// Land lands bookmark NAME, once every task on it is approved. It is safe to call repeatedly: with the PR already
// open for the same head, or the bookmark already pushed, it does nothing.
func (l *Lander) Land(name string) error {
	r := l.Repo
	unlock, err := r.Store.Lock("land-" + r.Name + "-" + name)
	if err != nil {
		return err
	}
	defer unlock()

	if pending, err := l.unapproved(name); err != nil {
		return err
	} else if len(pending) > 0 {
		l.ask(name, "not landed: not approved: "+strings.Join(pending, ", ")+"; approving the last of them lands it (remit approve)")
		return ErrNotLanded
	}

	if err := r.JJ.Fetch(); err != nil {
		fmt.Fprintf(os.Stderr, "remit: fetch failed, using local bookmarks: %v\n", err)
	}
	b := jj.Bookmark(name)
	exists, _ := r.JJ.Has(b)
	if !exists {
		if r.Store.Landed(r.Root, name) {
			return nil
		}
		l.ask(name, "not landed: no bookmark "+name+" in "+r.Name+"; create it on the work to land, then run 'remit land "+name+"'")
		return ErrNotLanded
	}

	clean, err := r.Clean(name)
	if err != nil && r.Freshen(name) == nil {
		clean, err = r.Clean(name)
	}
	if err != nil {
		l.ask(name, "not landed: "+err.Error()+"; check its files, run 'jj workspace update-stale' there, then 'remit land "+name+"'")
		return ErrNotLanded
	}
	if !clean {
		l.ask(name, "not landed: its workspace has uncommitted changes; its agent is fixing it; once it hands off, run 'remit land "+name+"'")
		l.tell(name, fmt.Sprintf("Landing %s was refused: this workspace has uncommitted changes. Commit them (`jj describe`, then `jj new`) or discard them, then hand off (`td handoff`). %s", name, userLands))
		return ErrNotLanded
	}
	if err := r.Advance(name); errors.Is(err, ws.ErrOffLine) {
		l.ask(name, "not landed: its workspace has commits that are not on "+name+"; its agent is fixing it; once it hands off, run 'remit land "+name+"'")
		l.tell(name, fmt.Sprintf("Landing %s was refused: this workspace has commits that don't descend from %s, so landing would leave them out. Rebase them onto %s (`jj rebase -s <first commit> -d %s`), then hand off (`td handoff`). %s", name, name, name, name, userLands))
		return ErrNotLanded
	} else if err != nil {
		return err
	}

	parents, err := r.JJ.BookmarkNames("heads(::" + b + "- & bookmarks() ~ ::trunk())")
	if err != nil {
		return err
	}
	waiting, err := r.Store.LoadWaiting(r.Root, name)
	if err != nil {
		return err
	}
	if len(parents) > 0 {
		w := state.Waiting{Name: name, Parents: parents}
		if waiting != nil {
			w.Base = waiting.Base
		}
		if err := r.Store.SaveWaiting(r.Root, w); err != nil {
			return err
		}
		l.notify(name, "waiting for "+strings.Join(parents, ", ")+" to reach trunk")
		return nil
	}

	from := "trunk()"
	if waiting != nil && waiting.Base != "" {
		from = waiting.Base
	}
	// jj refuses to push commits without a description, which a bookmark of
	// only empty commits usually is; there is nothing to push anyway.
	if work, err := r.JJ.Has(from + ".." + b + " ~ empty()"); err != nil {
		return err
	} else if !work {
		return l.landNothing(name)
	}

	trunk, remote, err := r.JJ.Trunk()
	if err != nil {
		l.ask(name, "not landed: "+err.Error()+"; fix it, then run 'remit land "+name+"'")
		return ErrNotLanded
	}
	push := r.Settings.Land == "push"
	if !push {
		if done, err := l.alreadyInReview(name); err != nil || done {
			return err
		}
	}

	// From inside the workspace, so its working copy follows the rebase
	// instead of going stale.
	in := r.JJ
	if info, err := os.Stat(r.Dir(name)); err == nil && info.IsDir() {
		in = r.JJ.In(r.Dir(name))
	}
	src := []string{"-b", b}
	if waiting != nil && waiting.Base != "" {
		src = []string{"-s", "roots(" + waiting.Base + ".." + b + ")"}
	}
	rebaseOp, err := in.Mutate("rebase", append(append([]string{"rebase"}, src...), "-d", "trunk()", "--skip-emptied")...)
	if err != nil {
		l.ask(name, "not landed: rebase failed: "+err.Error()+"; run 'remit land "+name+"' to retry")
		return ErrNotLanded
	}
	if conflicted, err := r.JJ.Has("trunk().." + b + " & conflicts()"); err != nil || conflicted {
		if rerr := in.OpRevert(rebaseOp); rerr != nil {
			l.ask(name, "rebase conflicted and undoing it failed: "+rerr.Error())
			return ErrNotLanded
		}
		l.ask(name, "not landed: conflicts with "+trunk+"; rebase undone; its agent is resolving it; once it hands off, run 'remit land "+name+"'")
		l.tell(name, fmt.Sprintf("Landing %s was refused: rebasing it onto %s conflicts. Rebase it yourself (`jj rebase -b %s -d 'trunk()'`), resolve the conflicts, make sure %s points at the resolved commit, then hand off (`td handoff`). %s", name, trunk, name, name, userLands))
		return ErrNotLanded
	}
	if err := r.Store.DeleteWaiting(r.Root, name); err != nil {
		return err
	}

	if push {
		return l.pushToTrunk(name, trunk, remote, in, rebaseOp)
	}
	return l.openPR(name, trunk, remote)
}

func (l *Lander) pushToTrunk(name, trunk, remote string, in jj.JJ, rebaseOp string) error {
	r := l.Repo
	setOp, err := r.JJ.Mutate("point bookmark", "bookmark", "set", trunk, "-r", jj.Bookmark(name))
	if err != nil {
		_ = in.OpRevert(rebaseOp)
		l.ask(name, "not landed: moving "+trunk+" failed; rebase undone; run 'remit land "+name+"' to retry")
		return ErrNotLanded
	}
	if err := r.JJ.Push(remote, trunk); err != nil {
		_ = r.JJ.OpRevert(setOp)
		_ = in.OpRevert(rebaseOp)
		l.ask(name, "not landed: pushing "+trunk+" failed; rebase undone; run 'remit land "+name+"' to retry")
		return ErrNotLanded
	}
	if err := r.Store.MarkLanded(r.Root, name); err != nil {
		return err
	}
	if err := r.DropBookmark(name); err != nil {
		return err
	}
	l.notify(name, "pushed to "+trunk)
	l.LandWaiting(name)
	return r.Finish(name)
}

// landNothing lands NAME, whose commits change no files, without a push or a
// PR: as if it had merged at once.
func (l *Lander) landNothing(name string) error {
	r := l.Repo
	if err := l.recordBases(name); err != nil {
		return err
	}
	if err := r.Store.DeleteWaiting(r.Root, name); err != nil {
		return err
	}
	if err := r.Store.MarkLanded(r.Root, name); err != nil {
		return err
	}
	if err := r.DropBookmark(name); err != nil {
		return err
	}
	l.notify(name, "nothing to land: its commits change no files; bookmark dropped")
	l.LandWaiting(name)
	return r.Finish(name)
}

// alreadyInReview reports whether NAME already has an open PR at its current
// head that is being followed.
func (l *Lander) alreadyInReview(name string) (bool, error) {
	rec, err := l.Repo.Store.LoadPR(l.Repo.Root, name)
	if err != nil || rec == nil {
		return false, err
	}
	head, err := l.Repo.JJ.Revs(jj.Bookmark(name))
	if err != nil || len(head) == 0 {
		return false, err
	}
	return rec.Head == head[0], nil
}

func (l *Lander) openPR(name, trunk, remote string) error {
	r := l.Repo
	_ = r.JJ.BookmarkTrack(name, remote)
	if err := r.JJ.Push(remote, name); err != nil {
		l.ask(name, "not landed: pushing "+name+" failed; run 'remit land "+name+"' to retry")
		return ErrNotLanded
	}
	head, err := r.JJ.Revs(jj.Bookmark(name))
	if err != nil || len(head) == 0 {
		return fmt.Errorf("resolving %s: %v", name, err)
	}
	pr, err := l.GH.PRForHead(name, head[0])
	if err == nil && (pr == nil || pr.State != "OPEN") {
		var title string
		title, err = r.JJ.OldestSubject("trunk().." + jj.Bookmark(name))
		if err == nil {
			pr, err = l.GH.Create(name, trunk, title)
		}
	}
	if err != nil {
		l.ask(name, "pushed, but opening the PR failed: "+err.Error()+"; run 'remit land "+name+"' to retry")
		return ErrNotLanded
	}
	rec, err := r.Store.LoadPR(r.Root, name)
	if err != nil {
		return err
	}
	first := rec == nil || rec.Number != pr.Number
	if first {
		rec = &state.PR{Repo: r.Root, Name: name, Number: pr.Number, URL: pr.URL}
	}
	rec.Head = head[0]
	rec.Login = l.Login
	// Told before the record is saved: saved, the PR is no longer new.
	if first {
		l.notify(name, "up for review: "+pr.URL)
		l.tell(name, fmt.Sprintf("%s is up for review as %s. Stay on it until it merges; review comments and failing checks will be sent to you here. Never merge it yourself.", name, pr.URL))
	}
	return r.Store.SavePR(*rec)
}

// Merged cleans up after NAME's PR merged: bookmarks stacked on it get the
// commit they forked from recorded (a squash merge leaves NAME's own commits
// outside trunk), NAME's bookmark goes, the waiting bookmarks land, and the
// workspace is removed (ws.Repo.Finish).
func (l *Lander) Merged(name string) error {
	r := l.Repo
	if err := r.JJ.Fetch(); err != nil {
		fmt.Fprintf(os.Stderr, "remit: fetch failed: %v\n", err)
	}
	b := jj.Bookmark(name)
	exists, _ := r.JJ.Has(b)
	if !exists {
		// A stop between deleting the bookmark here and on its remotes.
		if remotes, err := r.JJ.BookmarkRemotes(name); err != nil {
			return err
		} else if len(remotes) > 0 {
			if err := r.DropBookmark(name); err != nil {
				return err
			}
		}
	}
	if exists {
		if err := l.recordBases(name); err != nil {
			return err
		}
		if outside, _ := r.JJ.Has(b + " ~ ::trunk()"); outside {
			if err := r.DropBookmark(name); err != nil {
				return err
			}
		}
	}
	// Approving the bookmark's last task after the merge lands it again; this
	// tells that Land there is nothing left to do.
	if err := r.Store.MarkLanded(r.Root, name); err != nil {
		return err
	}
	l.LandWaiting(name)
	if err := r.Finish(name); err != nil {
		return err
	}
	// Last: until the record goes, the next poll sees the merge again and
	// redoes whatever a stop left undone.
	return r.Store.DeletePR(r.Root, name)
}

// recordBases records, on each bookmark waiting for NAME, the commit it forked
// from, so it lands without NAME's commits once NAME's bookmark is gone.
func (l *Lander) recordBases(name string) error {
	r := l.Repo
	children, err := r.Store.WaitingOn(r.Root, name)
	if err != nil {
		return err
	}
	for _, w := range children {
		base, err := r.JJ.Revs("heads(::" + jj.Bookmark(w.Name) + " & ::" + jj.Bookmark(name) + ")")
		if err != nil || len(base) == 0 {
			continue
		}
		w.Base = base[0]
		if err := r.Store.SaveWaiting(r.Root, w); err != nil {
			return err
		}
	}
	return nil
}

// LandWaiting lands the bookmarks that were waiting for parent.
func (l *Lander) LandWaiting(parent string) {
	children, err := l.Repo.Store.WaitingOn(l.Repo.Root, parent)
	if err != nil {
		l.ask(parent, "couldn't read the bookmarks waiting on it: "+err.Error())
		return
	}
	for _, w := range children {
		if err := l.Land(w.Name); err != nil && !errors.Is(err, ErrNotLanded) {
			l.ask(w.Name, "landing after "+parent+" failed: "+err.Error())
		}
	}
}
