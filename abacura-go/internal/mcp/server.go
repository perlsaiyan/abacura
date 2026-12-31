package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/ai"
	"github.com/perlsaiyan/abacura/abacura-go/internal/version"
)

const ProtocolVersion = "2025-03-26"

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

// Server exposes Abacura's live multi-session state, FTS5 logs, Atlas pathfinding,
// and guardrail-protected command tools over Streamable HTTP MCP on 127.0.0.1.
type Server struct {
	aiSvc     *ai.Service
	bindAddr  string
	authToken string
	httpSrv   *http.Server
	actualURL string
}

// NewServer creates a local loopback-only MCP HTTP server.
func NewServer(aiSvc *ai.Service, bindAddr, authToken string) (*Server, error) {
	if bindAddr == "" {
		bindAddr = "127.0.0.1:7331"
	}
	host, _, err := net.SplitHostPort(bindAddr)
	if err != nil {
		return nil, fmt.Errorf("invalid mcp bind_addr %q: %w", bindAddr, err)
	}
	ip := net.ParseIP(host)
	if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, fmt.Errorf("refusing non-loopback MCP bind address %q (must be 127.0.0.1 or ::1)", bindAddr)
	}
	return &Server{
		aiSvc:     aiSvc,
		bindAddr:  bindAddr,
		authToken: authToken,
	}, nil
}

// Start begins listening on 127.0.0.1 and serving `/mcp` in a background goroutine.
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.bindAddr)
	if err != nil {
		return fmt.Errorf("mcp listen %s: %w", s.bindAddr, err)
	}
	s.actualURL = "http://" + ln.Addr().String() + "/mcp"

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.handleMCP)
	mux.HandleFunc("/docs", s.handleDocs("all"))
	mux.HandleFunc("/docs/mcp", s.handleDocs("mcp"))
	mux.HandleFunc("/docs/lua", s.handleDocs("lua"))
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		s.handleDocs("all")(w, r)
	})

	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = s.httpSrv.Serve(ln)
	}()
	return nil
}

// URL returns the active HTTP endpoint URL (e.g., "http://127.0.0.1:7331/mcp").
func (s *Server) URL() string { return s.actualURL }

// Close gracefully shuts down the MCP HTTP server without stalling Ctrl-Q on keep-alive clients.
func (s *Server) Close() error {
	if s.httpSrv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	if err := s.httpSrv.Shutdown(ctx); err != nil {
		return s.httpSrv.Close()
	}
	return nil
}

func (s *Server) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.authToken != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got != s.authToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
	}
	return true
}

func (s *Server) handleDocs(topic string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(GuideMarkdown(topic)))
		}
	}
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPC(w, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
		})
		return
	}

	// JSON-RPC notifications (no ID) return 202 Accepted with empty body.
	if req.ID == nil && strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := s.dispatch(r.Context(), req)
	writeRPC(w, resp)
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVersion,
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "abacura-mcp",
					"version": version.Version,
				},
				"instructions": InitializeInstructions,
			},
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		defs := s.aiSvc.StandardTools()
		tools := make([]map[string]any, 0, len(defs)+1)
		tools = append(tools, getGuideToolDef())
		for _, td := range defs {
			tools = append(tools, map[string]any{
				"name":        td.Name,
				"description": td.Description,
				"inputSchema": td.Parameters,
			})
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": tools},
		}

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			}
		}
		if params.Name == "get_guide" {
			var args struct {
				Topic string `json:"topic"`
			}
			_ = json.Unmarshal(params.Arguments, &args)
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{{"type": "text", "text": GuideMarkdown(args.Topic)}},
				},
			}
		}
		defaultSes := "null"
		if names := s.aiSvc.Bridge.SessionNames(); len(names) > 0 {
			defaultSes = names[len(names)-1]
		}
		text := s.aiSvc.ExecuteTool(ctx, defaultSes, "mcp", params.Name, params.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		}

	case "resources/list":
		res := docResources()
		names := s.aiSvc.Bridge.SessionNames()
		for _, n := range names {
			res = append(res, map[string]any{
				"uri":      "abacura://sessions/" + n,
				"name":     "Session: " + n,
				"mimeType": "application/json",
			})
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"resources": res},
		}

	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(req.Params, &params)
		switch params.URI {
		case "abacura://docs/guide", "abacura://docs/all":
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"contents": []map[string]any{{
						"uri":      params.URI,
						"mimeType": "text/markdown",
						"text":     GuideMarkdown("all"),
					}},
				},
			}
		case "abacura://docs/mcp":
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"contents": []map[string]any{{
						"uri":      params.URI,
						"mimeType": "text/markdown",
						"text":     GuideMarkdown("mcp"),
					}},
				},
			}
		case "abacura://docs/lua":
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"contents": []map[string]any{{
						"uri":      params.URI,
						"mimeType": "text/markdown",
						"text":     GuideMarkdown("lua"),
					}},
				},
			}
		}
		name := strings.TrimPrefix(params.URI, "abacura://sessions/")
		stateText := s.aiSvc.ExecuteTool(ctx, name, "mcp", "get_session_state", json.RawMessage(fmt.Sprintf(`{"session":%q}`, name)))
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"contents": []map[string]any{{
					"uri":      params.URI,
					"mimeType": "application/json",
					"text":     stateText,
				}},
			},
		}

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
