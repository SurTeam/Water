package goagent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Worktree describes a Git worktree entry.
type Worktree struct {
	Path   string `json:"path"`
	Head   string `json:"head,omitempty"`
	Branch string `json:"branch,omitempty"`
	Bare   bool   `json:"bare,omitempty"`
}

// CreateWorktreeOptions configures git worktree creation.
type CreateWorktreeOptions struct {
	RepoDir string
	Path    string
	Branch  string
	BaseRef string
}

// RepoRoot resolves the top-level Git repository directory containing dir.
func RepoRoot(ctx context.Context, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	out, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not a git repository (%s): %w", dir, err)
	}
	return strings.TrimSpace(out), nil
}

// CreateWorktree creates an isolated Git worktree for an orchestrated agent run.
func CreateWorktree(ctx context.Context, opts CreateWorktreeOptions) (Worktree, error) {
	root, err := RepoRoot(ctx, opts.RepoDir)
	if err != nil {
		return Worktree{}, err
	}
	branch := strings.TrimSpace(opts.Branch)
	targetPath := strings.TrimSpace(opts.Path)
	if targetPath == "" {
		safeName := sanitizeWorktreeName(branch)
		if safeName == "" {
			safeName = "agent-worktree"
		}
		targetPath = filepath.Join(root, ".water-worktrees", safeName)
	} else if !filepath.IsAbs(targetPath) {
		targetPath = filepath.Join(root, targetPath)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return Worktree{}, err
	}

	args := []string{"worktree", "add"}
	if branch != "" {
		if gitRefExists(ctx, root, "refs/heads/"+branch) {
			args = append(args, targetPath, branch)
		} else {
			args = append(args, "-b", branch, targetPath)
			if base := strings.TrimSpace(opts.BaseRef); base != "" {
				args = append(args, base)
			}
		}
	} else {
		args = append(args, "--detach", targetPath)
		if base := strings.TrimSpace(opts.BaseRef); base != "" {
			args = append(args, base)
		}
	}

	if _, err := runGit(ctx, root, args...); err != nil {
		return Worktree{}, err
	}
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		absPath = targetPath
	}
	head, _ := runGit(ctx, absPath, "rev-parse", "HEAD")
	return Worktree{
		Path:   absPath,
		Head:   strings.TrimSpace(head),
		Branch: branch,
	}, nil
}

// ListWorktrees lists all Git worktrees in the repository containing repoDir.
func ListWorktrees(ctx context.Context, repoDir string) ([]Worktree, error) {
	root, err := RepoRoot(ctx, repoDir)
	if err != nil {
		return nil, err
	}
	out, err := runGit(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []Worktree
	var cur *Worktree
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			if cur != nil {
				list = append(list, *cur)
				cur = nil
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			if cur != nil {
				list = append(list, *cur)
			}
			cur = &Worktree{Path: strings.TrimPrefix(line, "worktree ")}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case cur != nil && line == "bare":
			cur.Bare = true
		}
	}
	if cur != nil {
		list = append(list, *cur)
	}
	return list, nil
}

// RemoveWorktree removes a Git worktree at path.
func RemoveWorktree(ctx context.Context, repoDir, path string, force bool) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("worktree path is required")
	}
	root, err := RepoRoot(ctx, repoDir)
	if err != nil {
		return err
	}
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, path)
	_, err = runGit(ctx, root, args...)
	return err
}

func gitRefExists(ctx context.Context, repoDir, ref string) bool {
	_, err := runGit(ctx, repoDir, "show-ref", "--verify", "--quiet", ref)
	return err == nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func sanitizeWorktreeName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.")
}
