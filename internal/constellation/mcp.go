package constellation

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// operator 用の stdio MCP シム(store と同じ流儀)。
// worker 遮断の実装は runner の実行プロファイルにこの MCP を配線しないことであり、
// ここは二重防御として CST_ROLE=worker のとき承認系ツールを公開せず・呼ばせない。

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpProperty struct {
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
}

type mcpInputSchema struct {
	Type       string                 `json:"type"`
	Properties map[string]mcpProperty `json:"properties"`
	Required   []string               `json:"required"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema mcpInputSchema `json:"inputSchema"`
	approval    bool
}

func schema(required []string, properties map[string]mcpProperty) mcpInputSchema {
	if properties == nil {
		properties = map[string]mcpProperty{}
	}
	if required == nil {
		required = []string{}
	}
	return mcpInputSchema{Type: "object", Properties: properties, Required: required}
}

var mcpTools = []mcpTool{
	{
		Name:        "inbox",
		Description: "判断待ち(実行承認待ち / submit 待ち / blocked / 受入待ち / 要確認 / 成果なし succeeded)を次に打つべきコマンド付きで返す",
		InputSchema: schema(nil, nil),
	},
	{
		Name:        "status",
		Description: "Request × Change × Run の結合ビューを返す",
		InputSchema: schema(nil, map[string]mcpProperty{"project": {Type: "string", Description: "project ラベルで絞る"}}),
	},
	{
		Name:        "show",
		Description: "T-0001 / run-... / <repo>:CH-0001 の詳細を返す",
		InputSchema: schema([]string{"ref"}, map[string]mcpProperty{"ref": {Type: "string"}}),
	},
	{
		Name:        "approve",
		Description: "実行承認(draft → ready)",
		InputSchema: schema([]string{"id"}, map[string]mcpProperty{"id": {Type: "string"}}),
		approval:    true,
	},
	{
		Name:        "submit",
		Description: "マージ承認(<repo>:CH-0001)",
		InputSchema: schema([]string{"ref"}, map[string]mcpProperty{"ref": {Type: "string"}}),
		approval:    true,
	},
	{
		Name:        "accept",
		Description: "受入(in_progress → done)",
		InputSchema: schema([]string{"id"}, map[string]mcpProperty{"id": {Type: "string"}}),
		approval:    true,
	},
	{
		Name:        "review",
		Description: "Change のレビュー記録(pass/fail)。forge change review への 1:1 中継",
		InputSchema: schema([]string{"ref", "verdict", "by"}, map[string]mcpProperty{
			"ref":     {Type: "string"},
			"verdict": {Type: "string", Description: "pass / fail"},
			"by":      {Type: "string"},
			"kind":    {Type: "string", Description: "human / operator。既定 operator"},
			"notes":   {Type: "string", Description: "レビューメモのファイルパス"},
		}),
		approval: true,
	},
	{
		Name:        "resolve",
		Description: "blocked な run の解消。choice 未指定なら選択肢を返す",
		InputSchema: schema([]string{"ref"}, map[string]mcpProperty{
			"ref":    {Type: "string"},
			"choice": {Type: "integer"},
		}),
		approval: true,
	},
	{
		Name:        "file_request",
		Description: "依頼を起票する(draft)",
		InputSchema: schema([]string{"title"}, map[string]mcpProperty{
			"title":   {Type: "string"},
			"kind":    {Type: "string", Description: "request(既定) / issue / bug"},
			"project": {Type: "string"},
			"level":   {Type: "string", Description: "S / A / B / C"},
			"body":    {Type: "string", Description: "## 目的 / ## 受入条件 / ## 検証方法"},
			"backlog": {Type: "boolean"},
		}),
	},
	{
		Name:        "file_issue",
		Description: "Issue / Bug を起票する",
		InputSchema: schema([]string{"title"}, map[string]mcpProperty{
			"title": {Type: "string"},
			"repo":  {Type: "string"},
			"kind":  {Type: "string", Description: "issue(既定)/ bug"},
			"body":  {Type: "string"},
		}),
	},
}

func visibleTools() []mcpTool {
	worker := IsWorker()
	tools := []mcpTool{}
	for _, tool := range mcpTools {
		if worker && tool.approval {
			continue
		}
		tools = append(tools, tool)
	}
	return tools
}

// RunMCP は stdio の JSON-RPC ループ(1 行 1 メッセージ)。
func RunMCP(cfg Config, input io.Reader, output io.Writer) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var message rpcMessage
		if err := json.Unmarshal(line, &message); err != nil {
			continue
		}
		if message.Method == "notifications/initialized" || len(message.ID) == 0 {
			continue
		}
		if err := handleRPC(cfg, output, message); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func handleRPC(cfg Config, output io.Writer, message rpcMessage) error {
	switch message.Method {
	case "initialize":
		return writeRPCResult(output, message.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "cst-mcp", "version": "0.1.0"},
		})
	case "tools/list":
		return writeRPCResult(output, message.ID, map[string]any{"tools": visibleTools()})
	case "tools/call":
		return handleToolCall(cfg, output, message.ID, message.Params)
	default:
		return writeRPCError(output, message.ID, -32601, "Method not found: "+message.Method)
	}
}

func argString(arguments map[string]any, name string) string {
	value, ok := arguments[name]
	if !ok || value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

func argInt(arguments map[string]any, name string) int {
	value, ok := arguments[name]
	if !ok || value == nil {
		return 0
	}
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case string:
		number := 0
		fmt.Sscanf(typed, "%d", &number)
		return number
	}
	return 0
}

func argBool(arguments map[string]any, name string) bool {
	value, ok := arguments[name].(bool)
	return ok && value
}

func handleToolCall(cfg Config, output io.Writer, id json.RawMessage, rawParams json.RawMessage) error {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(rawParams) != 0 {
		_ = json.Unmarshal(rawParams, &params)
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	known := false
	for _, tool := range mcpTools {
		if tool.Name != params.Name {
			continue
		}
		known = true
		if tool.approval && IsWorker() {
			return writeRPCError(output, id, -32000,
				"worker は "+params.Name+" を呼べません(承認系は human / operator の動詞)")
		}
	}
	if !known {
		return writeRPCError(output, id, -32602, "未知のツールです: "+params.Name)
	}

	t := newTools(cfg)
	state := loadState(t)
	text, err := callTool(state, params.Name, params.Arguments)
	if err != nil {
		return writeRPCError(output, id, -32000, err.Error())
	}
	return writeRPCResult(output, id, map[string]any{
		"content": []mcpContent{{Type: "text", Text: text}},
	})
}

func callTool(state *State, name string, arguments map[string]any) (string, error) {
	switch name {
	case "inbox":
		return jsonText(Inbox(state))
	case "status":
		return jsonText(Status(state, argString(arguments, "project")))
	case "show":
		result, err := Show(state, argString(arguments, "ref"))
		if err != nil {
			return "", err
		}
		return jsonText(result)
	case "approve":
		return Approve(state, argString(arguments, "id"))
	case "accept":
		return Accept(state, argString(arguments, "id"))
	case "submit":
		return Submit(state, argString(arguments, "ref"))
	case "review":
		kind := argString(arguments, "kind")
		if kind == "" {
			kind = "operator"
		}
		return Review(state, argString(arguments, "ref"), ReviewOptions{
			Verdict:   argString(arguments, "verdict"),
			By:        argString(arguments, "by"),
			Kind:      kind,
			NotesFile: argString(arguments, "notes"),
		})
	case "resolve":
		result, err := Resolve(state, argString(arguments, "ref"), argInt(arguments, "choice"))
		if err != nil {
			return "", err
		}
		return jsonText(result)
	case "file_request":
		id, err := FileRequest(state, FileRequestOptions{
			Title:   argString(arguments, "title"),
			Kind:    argString(arguments, "kind"),
			Project: argString(arguments, "project"),
			Level:   argString(arguments, "level"),
			Body:    argString(arguments, "body"),
			Backlog: argBool(arguments, "backlog"),
		})
		if err != nil {
			return "", err
		}
		return id, nil
	case "file_issue":
		kind := argString(arguments, "kind")
		if kind == "" {
			kind = "issue"
		}
		return FileIssue(state, argString(arguments, "repo"), kind,
			argString(arguments, "title"), argString(arguments, "body"))
	default:
		return "", newError("mcp", "未知のツールです: %s", name)
	}
}

func jsonText(value any) (string, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimRight(buffer.String(), "\n"), nil
}

func writeRPCResult(output io.Writer, id json.RawMessage, result any) error {
	return writeRPC(output, rpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func writeRPCError(output io.Writer, id json.RawMessage, code int, message string) error {
	return writeRPC(output, rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}})
}

func writeRPC(output io.Writer, response rpcResponse) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(response)
}
