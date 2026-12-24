package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/SurTeam/Water/internal/goagent"
	"github.com/google/uuid"
)

func runAgent(ctx cliContext, args []string) error {
	if len(args) == 0 {
		return errors.New("agent requires list, export, configure, test, or run")
	}
	if args[0] == "run" {
		return runAgentOrchestrated(args[1:])
	}
	command := map[string]any{}
	var configPath string
	for i := 1; i < len(args); i++ {
		if i+1 >= len(args) {
			return fmt.Errorf("%s requires a value", args[i])
		}
		flag, value := args[i], args[i+1]
		i++
		switch flag {
		case "--pane", "--terminal":
			id, err := uuid.Parse(value)
			if err != nil {
				return err
			}
			if flag == "--pane" {
				command["pane_id"] = id
			} else {
				command["terminal_id"] = id
			}
		case "--file":
			configPath = value
		default:
			return fmt.Errorf("unknown Agent option %s", flag)
		}
	}
	switch args[0] {
	case "list", "export":
		if len(command) > 0 || configPath != "" {
			return errors.New("agent list/export do not accept pane, terminal or file options")
		}
		command["type"] = "agents.inspect"
	case "configure", "test":
		if args[0] == "configure" {
			command["type"] = "agents.configure"
			if configPath == "" {
				return errors.New("agent configure requires --file with an Agent config object")
			}
		} else {
			command["type"] = "agents.test"
		}
		if configPath != "" {
			data, err := os.ReadFile(configPath)
			if err != nil {
				return err
			}
			cfg, err := goagent.ParseConfig(data)
			if err != nil {
				return err
			}
			command["config"] = cfg
		}
	default:
		return fmt.Errorf("unknown Agent command %q", args[0])
	}
	var out any
	if err := ctx.client.Dispatch(command, &out); err != nil {
		return err
	}
	if args[0] == "export" {
		return printJSON(out.(map[string]any)["config"])
	}
	return printJSON(out)
}

func runAgentOrchestrated(args []string) error {
	agentName, ok := option(args, "--agent")
	if !ok || agentName == "" {
		return errors.New("agent run requires --agent (claude, codex, or pi)")
	}
	prompt, ok := option(args, "--prompt")
	if !ok || prompt == "" {
		return errors.New("agent run requires --prompt")
	}
	timeoutMS, err := optionIntDefault(args, "--timeout-ms", 120000)
	if err != nil || timeoutMS < 1 {
		return errors.New("agent run --timeout-ms must be a positive integer")
	}
	approvalRaw, _ := option(args, "--approval-policy")
	var approvalPolicy goagent.ApprovalPolicy
	if approvalRaw != "" {
		switch approvalRaw {
		case string(goagent.ApprovalDeny), string(goagent.ApprovalAutoApprove):
			approvalPolicy = goagent.ApprovalPolicy(approvalRaw)
		default:
			return fmt.Errorf("invalid --approval-policy %q (want deny or auto_approve)", approvalRaw)
		}
	}

	req := goagent.SpawnRequest{
		Agent:          agentName,
		Prompt:         prompt,
		Wait:           true,
		TimeoutMS:      timeoutMS,
		ApprovalPolicy: approvalPolicy,
		NoSession:      hasFlag(args, "--no-session"),
		Worktree:       hasFlag(args, "--worktree"),
	}
	req.Binary, _ = option(args, "--binary")
	req.CWD, _ = option(args, "--cwd")
	req.Model, _ = option(args, "--model")
	req.Provider, _ = option(args, "--provider")
	req.Sandbox, _ = option(args, "--sandbox")
	req.PermissionMode, _ = option(args, "--permission-mode")
	req.MCPConfig, _ = option(args, "--mcp-config")
	req.WorktreeBranch, _ = option(args, "--worktree-branch")
	req.WorktreePath, _ = option(args, "--worktree-path")
	req.WorktreeBase, _ = option(args, "--worktree-base")
	removeWorktree := hasFlag(args, "--remove-worktree")

	mgr := goagent.NewManager()
	defer mgr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMS)*time.Millisecond+10*time.Second)
	defer cancel()

	snap, runErr := mgr.Spawn(ctx, req)
	if snap.ID != "" {
		_, stopErr := mgr.Stop(context.Background(), snap.ID, removeWorktree)
		if runErr == nil && stopErr != nil {
			runErr = stopErr
		}
	}
	if err := printJSON(snap); err != nil {
		return err
	}
	return runErr
}
