package goui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type protocolSessionItem struct {
	id      string
	path    string
	title   string
	modTime time.Time
}

const maxListedSessions = 200

// listCWDProtocolSessions lists saved sessions for the given provider and cwd.
// It is ONLY called on demand when the user clicks the Resume dropdown.
func listCWDProtocolSessions(provider, cwd, homeDir string) []protocolSessionItem {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || homeDir == "" {
			return nil
		}
	}
	switch provider {
	case "pi":
		return listPiSessionsForCWD(homeDir, cwd)
	case "claude":
		return listClaudeSessionsForCWD(homeDir, cwd)
	case "codex":
		return listCodexSessionsForCWD(homeDir, cwd)
	default:
		return nil
	}
}

func encodeDashPath(cwd string) string {
	cleaned := filepath.Clean(strings.TrimSpace(cwd))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	var sb strings.Builder
	for _, r := range cleaned {
		switch r {
		case '/', '\\', ':', ' ', '.', '_':
			sb.WriteByte('-')
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func findSubdirCaseInsensitive(base, target string) string {
	exact := filepath.Join(base, target)
	if info, err := os.Stat(exact); err == nil && info.IsDir() {
		return exact
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() && strings.EqualFold(e.Name(), target) {
			return filepath.Join(base, e.Name())
		}
	}
	return ""
}

func listPiSessionsForCWD(home, cwd string) []protocolSessionItem {
	cleaned := strings.TrimPrefix(filepath.Clean(strings.TrimSpace(cwd)), string(filepath.Separator))
	if cleaned == "" || cleaned == "." {
		return nil
	}
	encoded := "--" + strings.ReplaceAll(strings.ReplaceAll(cleaned, "/", "-"), "\\", "-") + "--"
	dir := findSubdirCaseInsensitive(filepath.Join(home, ".pi", "agent", "sessions"), encoded)
	if dir == "" {
		return nil
	}
	return collectJSONLSessions(dir, "pi", false)
}

func listClaudeSessionsForCWD(home, cwd string) []protocolSessionItem {
	encoded := encodeDashPath(cwd)
	if encoded == "" {
		return nil
	}
	dir := findSubdirCaseInsensitive(filepath.Join(home, ".claude", "projects"), encoded)
	if dir == "" {
		return nil
	}
	return collectJSONLSessions(dir, "claude", true)
}

func collectJSONLSessions(dir, provider string, skipSubagents bool) []protocolSessionItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type fileMeta struct {
		path    string
		name    string
		modTime time.Time
	}
	var files []fileMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		if skipSubagents && strings.HasPrefix(e.Name(), "agent-") {
			continue
		}
		if info, err := e.Info(); err == nil && info.Size() > 0 {
			files = append(files, fileMeta{
				path:    filepath.Join(dir, e.Name()),
				name:    e.Name(),
				modTime: info.ModTime(),
			})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.After(files[j].modTime) })
	if len(files) > maxListedSessions {
		files = files[:maxListedSessions]
	}
	items := make([]protocolSessionItem, 0, len(files))
	for _, f := range files {
		id, title := peekSessionSummary(provider, f.path, strings.TrimSuffix(f.name, ".jsonl"))
		items = append(items, protocolSessionItem{
			id:      id,
			path:    f.path,
			title:   title,
			modTime: f.modTime,
		})
	}
	return items
}

func listCodexSessionsForCWD(home, cwd string) []protocolSessionItem {
	base := filepath.Join(home, ".codex", "sessions")
	targetCWD := filepath.Clean(strings.TrimSpace(cwd))
	if targetCWD == "" || targetCWD == "." {
		return nil
	}
	type fileMeta struct {
		path    string
		modTime time.Time
	}
	var files []fileMeta
	years, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	sort.Slice(years, func(i, j int) bool { return years[i].Name() > years[j].Name() })
	for _, y := range years {
		if !y.IsDir() {
			continue
		}
		months, _ := os.ReadDir(filepath.Join(base, y.Name()))
		sort.Slice(months, func(i, j int) bool { return months[i].Name() > months[j].Name() })
		for _, m := range months {
			if !m.IsDir() {
				continue
			}
			days, _ := os.ReadDir(filepath.Join(base, y.Name(), m.Name()))
			sort.Slice(days, func(i, j int) bool { return days[i].Name() > days[j].Name() })
			for _, d := range days {
				if !d.IsDir() {
					continue
				}
				dayDir := filepath.Join(base, y.Name(), m.Name(), d.Name())
				entries, _ := os.ReadDir(dayDir)
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
						continue
					}
					if info, err := e.Info(); err == nil && info.Size() > 0 {
						files = append(files, fileMeta{path: filepath.Join(dayDir, e.Name()), modTime: info.ModTime()})
					}
				}
				if len(files) >= 200 {
					break
				}
			}
			if len(files) >= 200 {
				break
			}
		}
		if len(files) >= 200 {
			break
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.After(files[j].modTime) })
	var items []protocolSessionItem
	for _, f := range files {
		id, cwdMatch, title := peekCodexSessionSummary(f.path, targetCWD)
		if !cwdMatch {
			continue
		}
		items = append(items, protocolSessionItem{
			id:      id,
			path:    f.path,
			title:   title,
			modTime: f.modTime,
		})
		if len(items) >= maxListedSessions {
			break
		}
	}
	return items
}

func peekSessionSummary(provider, path, fallbackID string) (id, title string) {
	id = fallbackID
	f, err := os.Open(path)
	if err != nil {
		return id, shortSessionTitle(fallbackID)
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 32*1024)
	for i := 0; i < 60; i++ {
		line, err := r.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && len(line) < 512*1024 {
			switch provider {
			case "claude":
				var rec struct {
					Type      string          `json:"type"`
					AITitle   string          `json:"aiTitle"`
					SessionID string          `json:"sessionId"`
					Message   json.RawMessage `json:"message"`
				}
				if json.Unmarshal(line, &rec) == nil {
					if rec.SessionID != "" {
						id = rec.SessionID
					}
					if rec.Type == "ai-title" && rec.AITitle != "" {
						title = rec.AITitle
					}
					if title == "" && rec.Type == "user" {
						var msg struct {
							Content json.RawMessage `json:"content"`
						}
						if json.Unmarshal(rec.Message, &msg) == nil {
							if txt := cleanSessionPrompt(extractJSONText(msg.Content)); txt != "" {
								title = txt
							}
						}
					}
				}
			case "pi":
				var rec struct {
					Type    string          `json:"type"`
					ID      string          `json:"id"`
					Message json.RawMessage `json:"message"`
				}
				if json.Unmarshal(line, &rec) == nil {
					if rec.Type == "session" && rec.ID != "" {
						id = rec.ID
					}
					if title == "" && rec.Type == "message" {
						var msg struct {
							Role    string          `json:"role"`
							Content json.RawMessage `json:"content"`
						}
						if json.Unmarshal(rec.Message, &msg) == nil && msg.Role == "user" {
							if txt := cleanSessionPrompt(extractJSONText(msg.Content)); txt != "" {
								title = txt
							}
						}
					}
				}
			}
		}
		if title != "" && id != "" {
			break
		}
		if err != nil {
			break
		}
	}
	if title == "" {
		title = shortSessionTitle(id)
	}
	return id, shortSessionTitle(title)
}

func peekCodexSessionSummary(path, targetCWD string) (id string, matched bool, title string) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 32*1024)
	for i := 0; i < 40; i++ {
		line, err := r.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && len(line) < 512*1024 {
			var rec struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil {
				if rec.Type == "session_meta" {
					var meta struct {
						ID        string `json:"id"`
						SessionID string `json:"session_id"`
						CWD       string `json:"cwd"`
					}
					if json.Unmarshal(rec.Payload, &meta) == nil {
						if meta.SessionID != "" {
							id = meta.SessionID
						} else if meta.ID != "" {
							id = meta.ID
						}
						if meta.CWD != "" && strings.EqualFold(filepath.Clean(meta.CWD), targetCWD) {
							matched = true
						} else if meta.CWD != "" {
							return "", false, ""
						}
					}
				} else if matched && title == "" && rec.Type == "response_item" {
					var p struct {
						Type    string          `json:"type"`
						Role    string          `json:"role"`
						Content json.RawMessage `json:"content"`
					}
					if json.Unmarshal(rec.Payload, &p) == nil && p.Type == "message" && p.Role == "user" {
						if txt := cleanSessionPrompt(extractJSONText(p.Content)); txt != "" {
							title = txt
							break
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	if !matched {
		return "", false, ""
	}
	if title == "" {
		title = shortSessionTitle(id)
	}
	return id, true, shortSessionTitle(title)
}

func shortSessionTitle(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	runes := []rune(s)
	if len(runes) > 36 {
		return string(runes[:35]) + "…"
	}
	return s
}

func extractJSONText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if (b.Type == "text" || b.Type == "input_text" || b.Type == "output_text") && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.Join(parts, "\n")
}

func cleanSessionPrompt(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, p := range []string{"<environment_context>", "<user_instructions>", "<system-reminder>", "<local-command-caveat>", "<command-name>", "# AGENTS.md"} {
		if strings.HasPrefix(s, p) {
			return ""
		}
	}
	return s
}

// loadSessionHistoryMessages loads past messages of a chosen session when the user explicitly resumes it.
func loadSessionHistoryMessages(provider, path string) ([]chatMessage, string) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ""
	}
	defer f.Close()
	if info.Size() > 4*1024*1024 {
		if _, err := f.Seek(info.Size()-4*1024*1024, io.SeekStart); err == nil {
			r := bufio.NewReader(f)
			_, _ = r.ReadBytes('\n')
			return parseHistoryReader(provider, r)
		}
	}
	return parseHistoryReader(provider, bufio.NewReaderSize(f, 64*1024))
}

func buildNewSessionPath(provider, cwd, sessionID, homeDir string) string {
	if strings.TrimSpace(cwd) == "" || sessionID == "" {
		return ""
	}
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || homeDir == "" {
			return ""
		}
	}
	switch provider {
	case "claude":
		encoded := encodeDashPath(cwd)
		if encoded == "" {
			return ""
		}
		dir := findSubdirCaseInsensitive(filepath.Join(homeDir, ".claude", "projects"), encoded)
		if dir == "" {
			dir = filepath.Join(homeDir, ".claude", "projects", encoded)
		}
		return filepath.Join(dir, sessionID+".jsonl")
	case "pi":
		cleaned := strings.TrimPrefix(filepath.Clean(strings.TrimSpace(cwd)), string(filepath.Separator))
		if cleaned == "" || cleaned == "." {
			return ""
		}
		encoded := "--" + strings.ReplaceAll(strings.ReplaceAll(cleaned, "/", "-"), "\\", "-") + "--"
		dir := findSubdirCaseInsensitive(filepath.Join(homeDir, ".pi", "agent", "sessions"), encoded)
		if dir == "" {
			dir = filepath.Join(homeDir, ".pi", "agent", "sessions", encoded)
		}
		ts := time.Now().UTC().Format("2006-01-02T15-04-05.000Z")
		return filepath.Join(dir, ts+"_"+sessionID+".jsonl")
	default:
		return ""
	}
}

func findNewCodexSessionAfter(cwd, homeDir string, since time.Time) (id, path string) {
	items := listCWDProtocolSessions("codex", cwd, homeDir)
	for _, it := range items {
		if !it.modTime.Before(since.Add(-2 * time.Second)) {
			return it.id, it.path
		}
	}
	return "", ""
}

func parseHistoryReader(provider string, r *bufio.Reader) ([]chatMessage, string) {
	var msgs []chatMessage
	var model string
	var toolGroupIdx = -1

	addTool := func(id, name, summary string) {
		if name == "" {
			return
		}
		if toolGroupIdx < 0 || toolGroupIdx >= len(msgs) || msgs[toolGroupIdx].role != "tool" {
			msgs = append(msgs, chatMessage{role: "tool", sender: "Tools"})
			toolGroupIdx = len(msgs) - 1
		}
		m := &msgs[toolGroupIdx]
		m.tools = append(m.tools, chatToolCall{id: id, name: name, summary: summary, done: true})
		m.text = summarizeToolEntries(m.tools)
	}
	finishTool := func(id, output string, isError bool) {
		output = truncateToolOutput(output, 600)
		for mi := len(msgs) - 1; mi >= 0; mi-- {
			if msgs[mi].role != "tool" {
				continue
			}
			for ti := len(msgs[mi].tools) - 1; ti >= 0; ti-- {
				tc := &msgs[mi].tools[ti]
				if (id != "" && tc.id == id) || (id == "" && tc.output == "") {
					tc.done = true
					tc.isError = isError
					if output != "" {
						tc.output = output
					}
					return
				}
			}
		}
	}
	addMsg := func(role, textVal string, ts time.Time) {
		textVal = strings.TrimSpace(textVal)
		if textVal == "" {
			return
		}
		toolGroupIdx = -1
		if len(msgs) > 0 && msgs[len(msgs)-1].role == "assistant" && role == "assistant" {
			msgs[len(msgs)-1].text += "\n\n" + textVal
			return
		}
		sender := "You"
		if role == "assistant" {
			sender = chatProviderDisplayName(provider)
		}
		msgs = append(msgs, chatMessage{role: role, sender: sender, text: textVal, timestamp: ts})
	}

	for {
		line, err := r.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && len(line) <= 2*1024*1024 {
			switch provider {
			case "claude":
				var rec struct {
					Type        string          `json:"type"`
					IsSidechain bool            `json:"isSidechain"`
					IsMeta      bool            `json:"isMeta"`
					Timestamp   string          `json:"timestamp"`
					Message     json.RawMessage `json:"message"`
				}
				if json.Unmarshal(line, &rec) == nil && !rec.IsSidechain && !rec.IsMeta {
					ts, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
					var msg struct {
						Model   string          `json:"model"`
						Content json.RawMessage `json:"content"`
					}
					if json.Unmarshal(rec.Message, &msg) == nil {
						if msg.Model != "" {
							model = msg.Model
						}
						if rec.Type == "user" {
							var blocks []struct {
								Type      string          `json:"type"`
								ToolUseID string          `json:"tool_use_id"`
								Text      string          `json:"text"`
								Content   json.RawMessage `json:"content"`
								IsError   bool            `json:"is_error"`
							}
							if json.Unmarshal(msg.Content, &blocks) == nil {
								var userTexts []string
								for _, b := range blocks {
									if b.Type == "tool_result" {
										finishTool(b.ToolUseID, extractToolResultText(b.Content), b.IsError)
									} else if b.Type == "text" {
										if txt := cleanSessionPrompt(b.Text); txt != "" {
											userTexts = append(userTexts, txt)
										}
									}
								}
								if len(userTexts) > 0 {
									addMsg("user", strings.Join(userTexts, "\n"), ts.Local())
								}
							} else if txt := cleanSessionPrompt(extractJSONText(msg.Content)); txt != "" {
								addMsg("user", txt, ts.Local())
							}
						} else if rec.Type == "assistant" {
							var blocks []struct {
								Type  string          `json:"type"`
								ID    string          `json:"id"`
								Text  string          `json:"text"`
								Name  string          `json:"name"`
								Input json.RawMessage `json:"input"`
							}
							if json.Unmarshal(msg.Content, &blocks) == nil {
								for _, b := range blocks {
									if b.Type == "text" {
										addMsg("assistant", b.Text, ts.Local())
									} else if b.Type == "tool_use" {
										addTool(b.ID, b.Name, summarizeToolArgs(b.Input))
									}
								}
							}
						}
					}
				}
			case "pi":
				var rec struct {
					Type      string          `json:"type"`
					Timestamp string          `json:"timestamp"`
					ModelID   string          `json:"modelId"`
					Message   json.RawMessage `json:"message"`
				}
				if json.Unmarshal(line, &rec) == nil {
					if rec.Type == "model_change" && rec.ModelID != "" {
						model = rec.ModelID
					} else if rec.Type == "message" {
						ts, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
						var msg struct {
							Role       string          `json:"role"`
							ToolCallID string          `json:"toolCallId"`
							IsError    bool            `json:"isError"`
							Content    json.RawMessage `json:"content"`
						}
						if json.Unmarshal(rec.Message, &msg) == nil {
							switch msg.Role {
							case "user":
								if txt := cleanSessionPrompt(extractJSONText(msg.Content)); txt != "" {
									addMsg("user", txt, ts.Local())
								}
							case "toolResult":
								finishTool(msg.ToolCallID, extractToolResultText(msg.Content), msg.IsError)
							case "assistant":
								var blocks []struct {
									Type      string          `json:"type"`
									ID        string          `json:"id"`
									Text      string          `json:"text"`
									Name      string          `json:"name"`
									Arguments json.RawMessage `json:"arguments"`
								}
								if json.Unmarshal(msg.Content, &blocks) == nil {
									for _, b := range blocks {
										if b.Type == "text" {
											addMsg("assistant", b.Text, ts.Local())
										} else if b.Type == "toolCall" || b.Type == "tool_use" {
											addTool(b.ID, b.Name, summarizeToolArgs(b.Arguments))
										}
									}
								}
							}
						}
					}
				}
			case "codex":
				var rec struct {
					Type      string          `json:"type"`
					Timestamp string          `json:"timestamp"`
					Payload   json.RawMessage `json:"payload"`
				}
				if json.Unmarshal(line, &rec) == nil && rec.Type == "response_item" {
					ts, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
					var p struct {
						Type      string          `json:"type"`
						Role      string          `json:"role"`
						CallID    string          `json:"call_id"`
						Name      string          `json:"name"`
						Arguments string          `json:"arguments"`
						Output    string          `json:"output"`
						Content   json.RawMessage `json:"content"`
					}
					if json.Unmarshal(rec.Payload, &p) == nil {
						switch p.Type {
						case "function_call", "custom_tool_call":
							addTool(p.CallID, p.Name, summarizeToolArgs(json.RawMessage(p.Arguments)))
						case "function_call_output", "custom_tool_call_output":
							finishTool(p.CallID, p.Output, false)
						case "message":
							if p.Role == "user" {
								if txt := cleanSessionPrompt(extractJSONText(p.Content)); txt != "" {
									addMsg("user", txt, ts.Local())
								}
							} else if p.Role == "assistant" {
								addMsg("assistant", extractJSONText(p.Content), ts.Local())
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	if len(msgs) > 120 {
		msgs = msgs[len(msgs)-120:]
	}
	return msgs, model
}
