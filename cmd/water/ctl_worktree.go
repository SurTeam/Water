package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
)

func runWorktree(args []string) error {
	if len(args) == 0 {
		return errors.New("worktree requires create, list, or remove")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	switch args[0] {
	case "create":
		repoDir, _ := option(args, "--repo-dir")
		branch, _ := option(args, "--branch")
		path, _ := option(args, "--path")
		baseRef, _ := option(args, "--base-ref")
		wt, err := goagent.CreateWorktree(ctx, goagent.CreateWorktreeOptions{
			RepoDir: repoDir,
			Branch:  branch,
			Path:    path,
			BaseRef: baseRef,
		})
		if err != nil {
			return err
		}
		return printJSON(wt)

	case "list":
		repoDir, _ := option(args, "--repo-dir")
		list, err := goagent.ListWorktrees(ctx, repoDir)
		if err != nil {
			return err
		}
		return printJSON(map[string]any{"worktrees": list})

	case "remove":
		repoDir, _ := option(args, "--repo-dir")
		path, ok := option(args, "--path")
		if !ok && len(args) > 1 {
			path = args[1]
		}
		if path == "" {
			return errors.New("worktree remove requires --path")
		}
		if err := goagent.RemoveWorktree(ctx, repoDir, path, hasFlag(args, "--force")); err != nil {
			return err
		}
		return printJSON(map[string]any{"removed": path})

	default:
		return fmt.Errorf("unknown worktree command %q", args[0])
	}
}
