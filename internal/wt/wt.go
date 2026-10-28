// Package wt is the real core.Workspace: task worktrees on nr/<run>/<task>
// branches, branch-tip resolution, and the end-of-run integration branch.
//
// It never checks out, moves or writes main, master or the project's
// checked-out branch: the only refs it creates or moves live under nr/.
// Every git call goes through gitx.Repo so hooks, fsmonitor, attributes,
// replace refs and user config are disabled.
package wt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"forgejo.local/max/nightrunner/internal/core"
	"forgejo.local/max/nightrunner/internal/gitx"
)

// Git is the real core.Workspace.
type Git struct {
	// Identity for merge commits.
	Name, Email string // default "nightrunner", "nightrunner@localhost"
}

var _ core.Workspace = Git{}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// BranchName returns "nr/<run>/<task>".
func BranchName(run, task string) string { return "nr/" + run + "/" + task }

func (g Git) identity() []string {
	name, email := g.Name, g.Email
	if name == "" {
		name = "nightrunner"
	}
	if email == "" {
		email = "nightrunner@localhost"
	}
	return []string{"-c", "user.name=" + name, "-c", "user.email=" + email, "-c", "commit.gpgsign=false"}
}

// git runs git in dir and returns trimmed stdout. ctx cancellation kills it.
func (g Git) git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitx.Repo{Dir: dir}.Command(append(g.identity(), args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", cerr
		}
		return strings.TrimSpace(out.String()), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "),
			err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func requireSHA(what, s string) error {
	if !fullSHA.MatchString(s) {
		return fmt.Errorf("wt: %s %q is not a full 40-char SHA", what, s)
	}
	return nil
}

func (g Git) branchExists(ctx context.Context, project, branch string) bool {
	_, err := g.git(ctx, project, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

func validBranch(ctx context.Context, g Git, project, branch string) error {
	if _, err := g.git(ctx, project, "check-ref-format", "refs/heads/"+branch); err != nil {
		return fmt.Errorf("wt: invalid branch name %q", branch)
	}
	return nil
}

// Prepare creates the task worktree on nr/<run>/<task> at BaseSHA and merges
// each dependency head in order.
func (g Git) Prepare(ctx context.Context, req core.PrepareRequest) (core.Prepared, error) {
	if err := requireSHA("base", req.BaseSHA); err != nil {
		return core.Prepared{}, err
	}
	for _, h := range req.DepHeads {
		if err := requireSHA("dep head", h); err != nil {
			return core.Prepared{}, err
		}
	}
	branch := BranchName(req.Run, req.Task)
	if err := validBranch(ctx, g, req.Project, branch); err != nil {
		return core.Prepared{}, err
	}
	dir := filepath.Join(req.Root, req.Run, req.Task)
	p := core.Prepared{Dir: dir, Branch: branch}

	if g.branchExists(ctx, req.Project, branch) {
		// Resume: reuse only a live worktree that is on this branch.
		if _, err := os.Stat(dir); err != nil {
			return p, fmt.Errorf("wt: branch %s exists but worktree %s is missing", branch, dir)
		}
		cur, err := g.git(ctx, dir, "symbolic-ref", "--short", "HEAD")
		if err != nil || cur != branch {
			return p, fmt.Errorf("wt: branch %s exists but %s is on %q", branch, dir, cur)
		}
		sha, err := g.git(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return p, err
		}
		p.BaseSHA = sha
		return p, nil
	}

	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return p, err
	}
	if _, err := g.git(ctx, req.Project, "worktree", "add", "-b", branch, dir, req.BaseSHA); err != nil {
		return p, err
	}
	for _, h := range req.DepHeads {
		if _, err := g.git(ctx, dir, "merge", "--no-edit", h); err != nil {
			conflict := g.hasUnmerged(ctx, dir)
			_, _ = g.git(context.WithoutCancel(ctx), dir, "merge", "--abort")
			g.discard(ctx, req.Project, dir, branch)
			if conflict {
				return p, fmt.Errorf("%w: merging dependency head %s into %s", core.ErrMergeConflict, h, branch)
			}
			return p, fmt.Errorf("wt: merging dependency head %s: %w", h, err)
		}
	}
	sha, err := g.git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return p, err
	}
	p.BaseSHA = sha
	return p, nil
}

func (g Git) hasUnmerged(ctx context.Context, dir string) bool {
	out, err := g.git(context.WithoutCancel(ctx), dir, "diff", "--name-only", "--diff-filter=U")
	return err == nil && out != ""
}

// discard removes a half-built worktree and its branch (best effort, even
// when ctx is already cancelled).
func (g Git) discard(ctx context.Context, project, dir, branch string) {
	ctx = context.WithoutCancel(ctx)
	_, _ = g.git(ctx, project, "worktree", "remove", "--force", dir)
	_ = os.RemoveAll(dir)
	_, _ = g.git(ctx, project, "worktree", "prune")
	_, _ = g.git(ctx, project, "branch", "-D", branch)
}

// Head returns the full SHA of refs/heads/<branch>.
func (g Git) Head(ctx context.Context, project, branch string) (string, error) {
	out, err := g.git(ctx, project, "rev-parse", "--verify", "--end-of-options", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", err
	}
	if err := requireSHA("head of "+branch, out); err != nil {
		return "", err
	}
	return out, nil
}

// Remove deletes a task worktree directory and prunes. The branch is kept.
func (g Git) Remove(ctx context.Context, project, dir string) error {
	return g.removeTree(ctx, project, dir)
}

func (g Git) removeTree(ctx context.Context, project, dir string) error {
	if _, err := os.Stat(dir); err == nil {
		if _, err := g.git(ctx, project, "worktree", "remove", "--force", dir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err := g.git(ctx, project, "worktree", "prune")
	return err
}

// AddDetached creates a throwaway detached worktree of sha at dir.
func (g Git) AddDetached(ctx context.Context, project, sha, dir string) error {
	if err := requireSHA("sha", sha); err != nil {
		return err
	}
	_, err := g.git(ctx, project, "worktree", "add", "--detach", dir, sha)
	return err
}

// RemoveDetached removes a worktree made by AddDetached and prunes.
func (g Git) RemoveDetached(ctx context.Context, project, dir string) error {
	return g.removeTree(ctx, project, dir)
}

// checkedOut reports whether branch is checked out in any worktree of project.
func (g Git) checkedOut(ctx context.Context, project, branch string) (bool, error) {
	out, err := g.git(ctx, project, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(out, "\n") {
		if l == "branch refs/heads/"+branch {
			return true, nil
		}
	}
	return false, nil
}

// Integrate creates or resets branch (which must be under nr/) at baseSHA
// and merges heads in order, returning the new tip. On conflict the branch is
// left at the last good merge and the error wraps core.ErrMergeConflict.
func (g Git) Integrate(ctx context.Context, project, branch, baseSHA string, heads []string) (string, error) {
	if !strings.HasPrefix(branch, "nr/") {
		return "", fmt.Errorf("wt: refusing to integrate into %q: branch must be under nr/", branch)
	}
	if err := validBranch(ctx, g, project, branch); err != nil {
		return "", err
	}
	if err := requireSHA("base", baseSHA); err != nil {
		return "", err
	}
	for _, h := range heads {
		if err := requireSHA("head", h); err != nil {
			return "", err
		}
	}
	if used, err := g.checkedOut(ctx, project, branch); err != nil {
		return "", err
	} else if used {
		return "", fmt.Errorf("wt: branch %s is checked out in a worktree", branch)
	}
	if _, err := g.git(ctx, project, "branch", "-f", branch, baseSHA); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "nr-integrate-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if _, err := g.git(ctx, project, "worktree", "add", tmp, branch); err != nil {
		return "", err
	}
	defer func() {
		bg := context.WithoutCancel(ctx)
		_, _ = g.git(bg, project, "worktree", "remove", "--force", tmp)
		_, _ = g.git(bg, project, "worktree", "prune")
	}()
	for _, h := range heads {
		if _, err := g.git(ctx, tmp, "merge", "--no-edit", h); err != nil {
			conflict := g.hasUnmerged(ctx, tmp)
			_, _ = g.git(context.WithoutCancel(ctx), tmp, "merge", "--abort")
			if conflict {
				return "", fmt.Errorf("%w: merging head %s into %s", core.ErrMergeConflict, h, branch)
			}
			return "", fmt.Errorf("wt: merging head %s: %w", h, err)
		}
	}
	return g.git(ctx, tmp, "rev-parse", "HEAD")
}
