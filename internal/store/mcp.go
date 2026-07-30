package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

type mcpOptions struct {
	LogFile   string
	SkillsDir string
	Project   string
}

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

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema mcpInputSchema `json:"inputSchema"`
}

type mcpInputSchema struct {
	Type       string                 `json:"type"`
	Properties map[string]mcpProperty `json:"properties"`
	Required   []string               `json:"required"`
}

type mcpProperty struct {
	Type string `json:"type"`
}

var mcpTools = []mcpTool{
	{
		Name:        "search_knowledge",
		Description: "知識リポジトリを自由語クエリで検索し、name/score/description を返す",
		InputSchema: mcpInputSchema{
			Type:       "object",
			Properties: map[string]mcpProperty{"query": {Type: "string"}},
			Required:   []string{"query"},
		},
	},
	{
		Name:        "get_entry",
		Description: "エントリの本文を取得する。kind=skill かつ skills-dir 指定時は配置も行う",
		InputSchema: mcpInputSchema{
			Type:       "object",
			Properties: map[string]mcpProperty{"name": {Type: "string"}},
			Required:   []string{"name"},
		},
	},
}

func runMCPServer(storePath string, options mcpOptions, input io.Reader, output io.Writer) error {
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
		if err := handleRPCMessage(storePath, options, output, message); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func handleRPCMessage(storePath string, options mcpOptions, output io.Writer, message rpcMessage) error {
	switch message.Method {
	case "initialize":
		return writeRPCResult(output, message.ID, map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "know-mcp", "version": "0.1.0"},
		})
	case "tools/list":
		return writeRPCResult(output, message.ID, map[string]any{"tools": mcpTools})
	case "tools/call":
		return handleToolCall(storePath, options, output, message.ID, message.Params)
	default:
		return writeRPCError(output, message.ID, -32601, "Method not found: "+message.Method)
	}
}

func handleToolCall(storePath string, options mcpOptions, output io.Writer, id, rawParams json.RawMessage) error {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(rawParams) != 0 {
		_ = json.Unmarshal(rawParams, &params)
	}
	switch params.Name {
	case "search_knowledge":
		query := stringifyJSONValue(params.Arguments["query"])
		results, err := searchEntries(storePath, SearchOptions{
			Query: query, Project: options.Project, LogFile: options.LogFile,
		})
		if err != nil {
			return err
		}
		return writeRPCResult(output, id, map[string]any{
			"content": []mcpContent{{Type: "text", Text: formatSearchResults(results)}},
		})
	case "get_entry":
		name := stringifyJSONValue(params.Arguments["name"])
		result, err := getEntry(storePath, name, GetOptions{
			LogFile:   options.LogFile,
			SkillsDir: options.SkillsDir,
		})
		if err != nil {
			return writeRPCError(output, id, -32000, err.Error())
		}
		response := map[string]any{
			"content": []mcpContent{{Type: "text", Text: result.Body}},
		}
		if result.PlacedPath != "" {
			response["placed"] = true
			response["placedPath"] = result.PlacedPath
		}
		return writeRPCResult(output, id, response)
	default:
		return writeRPCError(output, id, -32602, "未知のツールです: "+params.Name)
	}
}

func stringifyJSONValue(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
}

func writeRPCResult(output io.Writer, id json.RawMessage, result any) error {
	return writeRPC(output, rpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func writeRPCError(output io.Writer, id json.RawMessage, code int, message string) error {
	return writeRPC(output, rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
}

func writeRPC(output io.Writer, response rpcResponse) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(response)
}
