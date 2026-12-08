package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/bloxsome/gmail-cleaner-go/internal/models"
	"github.com/bloxsome/gmail-cleaner-go/internal/state"
)

const (
	defaultProtocolVersion = "2024-11-05"
	maxScannerTokenSize    = 4 * 1024 * 1024 // 4 MiB

	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// Options configures the MCP stdio server.
type Options struct {
	AllowMutations bool
	ServerName     string
	ServerVersion  string
}

// GmailService abstracts Gmail operations for the MCP server.
// *gmail.Service satisfies this interface.
type GmailService interface {
	ScanEmails(ctx context.Context, limit int, filters *models.Filters)
	UnsubscribeSingle(ctx context.Context, domain, link string) models.UnsubscribeResult
	ScanSendersForDelete(ctx context.Context, limit int, filters *models.Filters)
	DeleteEmailsBySender(ctx context.Context, sender string) models.DeleteEmailsResult
	DeleteEmailsBulkBackground(ctx context.Context, senders []string)
	GetUnreadCount(ctx context.Context) models.UnreadCountResult
	MarkEmailsAsRead(ctx context.Context, count int, filters *models.Filters)
	ArchiveEmailsBackground(ctx context.Context, senders []string)
	MarkImportantBackground(ctx context.Context, senders []string, important bool)
	GetLabels(ctx context.Context) models.LabelsListResult
	CreateLabel(ctx context.Context, name string) models.CreateLabelResult
	DeleteLabel(ctx context.Context, labelID string) models.DeleteLabelResult
	ApplyLabelToSendersBackground(ctx context.Context, labelID string, senders []string)
	RemoveLabelFromSendersBackground(ctx context.Context, labelID string, senders []string)
}

// ToolDefinition describes an MCP tool exposed via tools/list.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolHandler func(ctx context.Context, args json.RawMessage) (any, bool)

type toolEntry struct {
	def     ToolDefinition
	handler toolHandler
}

// Server implements a zero-dependency MCP JSON-RPC 2.0 stdio server.
type Server struct {
	state   *state.AppState
	gmail   GmailService
	opts    Options
	writeMu sync.Mutex
	opMu    sync.Mutex
	tools   []toolEntry
	toolMap map[string]toolEntry
}

// NewServer constructs an MCP Server with registered read-only tools and,
// when opts.AllowMutations is true, mutating tools (which default to dry_run=true).
func NewServer(st *state.AppState, svc GmailService, opts Options) *Server {
	if st == nil {
		st = state.New()
	}
	if opts.ServerName == "" {
		opts.ServerName = "gmail-cleaner"
	}
	if opts.ServerVersion == "" {
		opts.ServerVersion = "1.0.0"
	}

	s := &Server{
		state:   st,
		gmail:   svc,
		opts:    opts,
		toolMap: make(map[string]toolEntry),
	}
	s.registerTools()
	return s
}

func (s *Server) registerTool(def ToolDefinition, handler toolHandler) {
	entry := toolEntry{def: def, handler: handler}
	s.tools = append(s.tools, entry)
	s.toolMap[def.Name] = entry
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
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
	Data    any    `json:"data,omitempty"`
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type initializeResult struct {
	ProtocolVersion string             `json:"protocolVersion"`
	Capabilities    serverCapabilities `json:"capabilities"`
	ServerInfo      serverInfo         `json:"serverInfo"`
}

type serverCapabilities struct {
	Tools *toolsCapability `json:"tools"`
}

type toolsCapability struct{}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type toolsListResult struct {
	Tools []ToolDefinition `json:"tools"`
}

type callToolParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError"`
}

// Serve reads newline-delimited JSON-RPC 2.0 messages from r and writes
// single-line JSON-RPC responses to w until r reaches EOF or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerTokenSize)

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}

		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		resp := s.handleLine(ctx, line)
		if resp == nil {
			continue
		}

		if err := s.writeResponse(w, *resp); err != nil {
			return err
		}
	}

	if err := scanner.Err(); err != nil {
		return err
	}
	return nil
}

func (s *Server) handleLine(ctx context.Context, line []byte) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error: &rpcError{
				Code:    codeParseError,
				Message: "parse error: " + err.Error(),
			},
		}
	}

	isNotification := len(bytes.TrimSpace(req.ID)) == 0
	if req.Method == "notifications/initialized" || isNotification {
		return nil
	}

	if req.JSONRPC != "2.0" {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeInvalidRequest,
				Message: "invalid request: jsonrpc must be \"2.0\"",
			},
		}
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "ping":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  json.RawMessage("{}"),
		}
	case "tools/list":
		return s.handleToolsList(req)
	case "tools/call":
		return s.handleToolsCall(ctx, req)
	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeMethodNotFound,
				Message: fmt.Sprintf("method not found: %s", req.Method),
			},
		}
	}
}

func (s *Server) handleInitialize(req rpcRequest) *rpcResponse {
	var params initializeParams
	if trimmed := bytes.TrimSpace(req.Params); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &params); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error: &rpcError{
					Code:    codeInvalidParams,
					Message: "invalid initialize params: " + err.Error(),
				},
			}
		}
	}

	version := negotiateProtocolVersion(params.ProtocolVersion)
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: initializeResult{
			ProtocolVersion: version,
			Capabilities: serverCapabilities{
				Tools: &toolsCapability{},
			},
			ServerInfo: serverInfo{
				Name:    s.opts.ServerName,
				Version: s.opts.ServerVersion,
			},
		},
	}
}

func negotiateProtocolVersion(clientVersion string) string {
	switch clientVersion {
	case "2024-11-05", "2025-03-26":
		return clientVersion
	default:
		return defaultProtocolVersion
	}
}

func (s *Server) handleToolsList(req rpcRequest) *rpcResponse {
	defs := make([]ToolDefinition, 0, len(s.tools))
	for _, t := range s.tools {
		defs = append(defs, t.def)
	}
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result:  toolsListResult{Tools: defs},
	}
}

func (s *Server) handleToolsCall(ctx context.Context, req rpcRequest) *rpcResponse {
	trimmed := bytes.TrimSpace(req.Params)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeInvalidParams,
				Message: "invalid params: missing tool call parameters",
			},
		}
	}

	var params callToolParams
	if err := json.Unmarshal(trimmed, &params); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeInvalidParams,
				Message: "invalid params: " + err.Error(),
			},
		}
	}

	name := strings.TrimSpace(params.Name)
	if name == "" {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeInvalidParams,
				Message: "invalid params: tool name is required",
			},
		}
	}

	entry, ok := s.toolMap[name]
	if !ok {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &rpcError{
				Code:    codeInvalidParams,
				Message: fmt.Sprintf("tool not found: %s", name),
			},
		}
	}

	s.opMu.Lock()
	payload, isErr := entry.handler(ctx, params.Arguments)
	s.opMu.Unlock()

	pretty, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		pretty = []byte(fmt.Sprintf(`{"error": %q}`, err.Error()))
		isErr = true
	}

	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      req.ID,
		Result: callToolResult{
			Content: []textContent{
				{
					Type: "text",
					Text: string(pretty),
				},
			},
			IsError: isErr,
		},
	}
}

func (s *Server) writeResponse(w io.Writer, resp rpcResponse) error {
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	data = append(data, '\n')

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = w.Write(data)
	return err
}
