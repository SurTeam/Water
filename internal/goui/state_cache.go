package goui

import (
	"encoding/json"
	"slices"
	"sort"

	"github.com/SurTeam/Water/internal/gomodel"
	"github.com/google/uuid"
)

// parsedStateCache holds derived views of gomodel.StateDump that only depend
// on server-published workspaces and agents. Caching by StateRevision avoids
// repeating dozens of JSON marshal/unmarshal calls on every Update and Draw.
type parsedStateCache struct {
	revision   uint64
	tabTrees   map[uuid.UUID]*paneTree
	baseAgents []nativeAgent
	commands   []foregroundCommand
}

func buildParsedStateCache(state gomodel.StateDump) *parsedStateCache {
	tabTrees := make(map[uuid.UUID]*paneTree)
	commandsByTerm := make(map[uuid.UUID]foregroundCommand)
	workspaceTitles := make(map[uuid.UUID]string, len(state.Workspaces))
	for _, ws := range state.Workspaces {
		workspaceTitles[ws.ID] = ws.Title
		for _, tab := range ws.Tabs {
			var root paneTree
			if json.Unmarshal(tab.Tree, &root) == nil {
				treeCopy := root
				tabTrees[tab.ID] = &treeCopy
				tabCommands := make(map[uuid.UUID]foregroundCommand)
				collectForegroundCommands(&treeCopy, tabCommands)
				for id, cmd := range tabCommands {
					cmd.workspace, cmd.tab = ws.ID, tab.ID
					commandsByTerm[id] = cmd
				}
			}
		}
	}
	commands := make([]foregroundCommand, 0, len(commandsByTerm))
	for _, cmd := range commandsByTerm {
		commands = append(commands, cmd)
	}
	sort.Slice(commands, func(i, j int) bool { return commands[i].terminal.String() < commands[j].terminal.String() })

	baseAgents := sidebarAgents(state)
	for i := range baseAgents {
		baseAgents[i].workspaceName = workspaceTitles[baseAgents[i].workspace]
	}

	return &parsedStateCache{
		revision:   state.StateRevision,
		tabTrees:   tabTrees,
		baseAgents: baseAgents,
		commands:   commands,
	}
}

func (c *WorkspaceClient) parsedState(state gomodel.StateDump) *parsedStateCache {
	// Direct unit tests often mutate synthetic StateDumps with revision 0.
	if c == nil || state.StateRevision == 0 {
		return buildParsedStateCache(state)
	}
	c.stateCacheMu.Lock()
	defer c.stateCacheMu.Unlock()
	if c.stateCache != nil && c.stateCache.revision == state.StateRevision {
		return c.stateCache
	}
	cache := buildParsedStateCache(state)
	c.stateCache = cache
	return cache
}

func (c *WorkspaceClient) invalidateStateCache() {
	if c == nil {
		return
	}
	c.stateCacheMu.Lock()
	c.stateCache = nil
	c.stateCacheMu.Unlock()
}

func (c *WorkspaceClient) cachedTabTree(state gomodel.StateDump, tab gomodel.TabDump) *paneTree {
	if tree := c.parsedState(state).tabTrees[tab.ID]; tree != nil {
		return tree
	}
	var root paneTree
	if json.Unmarshal(tab.Tree, &root) != nil {
		return nil
	}
	return &root
}

func (c *WorkspaceClient) cachedBaseAgents(state gomodel.StateDump) []nativeAgent {
	return slices.Clone(c.parsedState(state).baseAgents)
}

func (c *WorkspaceClient) cachedForegroundCommands(state gomodel.StateDump) []foregroundCommand {
	return c.parsedState(state).commands
}
