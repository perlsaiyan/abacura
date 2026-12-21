package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/config"
)

// Role identifies a chat message author.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ToolDef describes a callable tool exposed to an LLM.
type ToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ToolCall represents a single model-requested tool invocation.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Message is a provider-agnostic conversation message.
type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
}

// ChatRequest is a single provider-agnostic completion/tool-calling request.
type ChatRequest struct {
	System      string
	Messages    []Message
	Tools       []ToolDef
	MaxTokens   int
	Temperature float64
	OnDelta     func(chunk string) // Optional streaming callback for live UI display
}

// ChatResponse is a normalized model reply.
type ChatResponse struct {
	Content   string
	ToolCalls []ToolCall
	Model     string
}

// Provider is implemented by Anthropic, Gemini, OpenAI/Ollama, and mock test providers.
type Provider interface {
	Name() string
	Complete(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// TaskKind selects which routed provider handles a feature.
type TaskKind string

const (
	TaskChat   TaskKind = "chat"
	TaskAgent  TaskKind = "agent"
	TaskDigest TaskKind = "digest"
	TaskAuthor TaskKind = "author"
)

// Router resolves configured providers by TaskKind with clean fallbacks.
type Router struct {
	providers map[string]Provider
	routing   config.AIRoutingConfig
}

// NewRouter builds a provider Router from config.AIConfig, automatically falling back
// to standard environment API keys (ANTHROPIC_API_KEY, GEMINI_API_KEY, OPENAI_API_KEY)
// when no explicit providers are configured.
func NewRouter(cfg config.AIConfig) *Router {
	r := &Router{
		providers: make(map[string]Provider),
		routing:   cfg.Routing,
	}
	client := &http.Client{Timeout: 90 * time.Second}
	for name, entry := range cfg.Providers {
		p := newProviderFromEntry(name, entry, client)
		if p != nil {
			r.providers[name] = p
		}
	}

	// Zero-config env auto-detection when user hasn't configured [ai.providers.*] yet.
	if len(r.providers) == 0 {
		if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
			r.providers["env-anthropic"] = &AnthropicProvider{
				name: "env-anthropic", baseURL: "https://api.anthropic.com",
				apiKey: key, model: "claude-sonnet-4-20250514", client: client,
			}
		}
		if key := os.Getenv("GEMINI_API_KEY"); key != "" {
			r.providers["env-gemini"] = &GeminiProvider{
				name: "env-gemini", baseURL: "https://generativelanguage.googleapis.com",
				apiKey: key, model: "gemini-2.5-flash", client: client,
			}
		}
		if key := os.Getenv("OPENAI_API_KEY"); key != "" {
			r.providers["env-openai"] = &OpenAIProvider{
				name: "env-openai", baseURL: "https://api.openai.com/v1",
				apiKey: key, model: "gpt-4o-mini", client: client,
			}
		}
	}
	return r
}

// ProviderNames returns the names of all registered/auto-detected providers.
func (r *Router) ProviderNames() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.providers))
	for name := range r.providers {
		names = append(names, name)
	}
	return names
}

// Register allows tests or extensions to inject a custom Provider.
func (r *Router) Register(name string, p Provider) {
	if r.providers == nil {
		r.providers = make(map[string]Provider)
	}
	r.providers[name] = p
}

// For returns the provider configured for task, falling back to ChatModel or any registered provider.
func (r *Router) For(task TaskKind) (Provider, error) {
	if r == nil || len(r.providers) == 0 {
		return nil, fmt.Errorf("no AI providers configured (add [ai.providers.*] in config.toml)")
	}
	var target string
	switch task {
	case TaskChat:
		target = r.routing.ChatModel
	case TaskAgent:
		target = r.routing.AgentModel
	case TaskDigest:
		target = r.routing.DigestModel
	case TaskAuthor:
		target = r.routing.AuthorModel
	}
	if target != "" {
		if p, ok := r.providers[target]; ok {
			return p, nil
		}
	}
	if r.routing.ChatModel != "" {
		if p, ok := r.providers[r.routing.ChatModel]; ok {
			return p, nil
		}
	}
	for _, p := range r.providers {
		return p, nil
	}
	return nil, fmt.Errorf("no AI provider available for %s", task)
}

func newProviderFromEntry(name string, entry config.AIProviderEntry, httpClient *http.Client) Provider {
	apiKey := ""
	if entry.APIKeyEnv != "" {
		apiKey = os.Getenv(entry.APIKeyEnv)
	}
	switch strings.ToLower(entry.Kind) {
	case "anthropic":
		base := entry.BaseURL
		if base == "" {
			base = "https://api.anthropic.com"
		}
		return &AnthropicProvider{name: name, baseURL: strings.TrimRight(base, "/"), apiKey: apiKey, model: entry.Model, client: httpClient}
	case "gemini", "google":
		base := entry.BaseURL
		if base == "" {
			base = "https://generativelanguage.googleapis.com"
		}
		return &GeminiProvider{name: name, baseURL: strings.TrimRight(base, "/"), apiKey: apiKey, model: entry.Model, client: httpClient}
	case "openai", "ollama", "openrouter", "":
		base := entry.BaseURL
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		return &OpenAIProvider{name: name, baseURL: strings.TrimRight(base, "/"), apiKey: apiKey, model: entry.Model, client: httpClient}
	default:
		return nil
	}
}

// --- OpenAI / Ollama / OpenRouter Provider ---

type OpenAIProvider struct {
	name    string
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

func (p *OpenAIProvider) Name() string { return p.name }

func (p *OpenAIProvider) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	msgs := make([]map[string]any, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.System})
	}
	for _, m := range req.Messages {
		entry := map[string]any{"role": string(m.Role)}
		if m.Content != "" {
			entry["content"] = m.Content
		}
		if m.ToolCallID != "" {
			entry["tool_call_id"] = m.ToolCallID
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]map[string]any, 0, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				tcs = append(tcs, map[string]any{
					"id":   tc.ID,
					"type": "function",
					"function": map[string]any{
						"name":      tc.Name,
						"arguments": string(tc.Arguments),
					},
				})
			}
			entry["tool_calls"] = tcs
		}
		msgs = append(msgs, entry)
	}

	body := map[string]any{
		"model":    p.model,
		"messages": msgs,
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        td.Name,
					"description": td.Description,
					"parameters":  td.Parameters,
				},
			})
		}
		body["tools"] = tools
	}
	stream := req.OnDelta != nil && len(req.Tools) == 0
	if stream {
		body["stream"] = true
	}

	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, fmt.Errorf("openai %s (%d): %s", p.name, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	if stream {
		var full strings.Builder
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(payload), &chunk) == nil && len(chunk.Choices) > 0 {
				delta := chunk.Choices[0].Delta.Content
				if delta != "" {
					full.WriteString(delta)
					req.OnDelta(delta)
				}
			}
		}
		return ChatResponse{Content: full.String(), Model: p.model}, sc.Err()
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return ChatResponse{}, err
	}
	if len(parsed.Choices) == 0 {
		return ChatResponse{Model: p.model}, nil
	}
	out := ChatResponse{
		Content: parsed.Choices[0].Message.Content,
		Model:   p.model,
	}
	for _, tc := range parsed.Choices[0].Message.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: json.RawMessage(tc.Function.Arguments),
		})
	}
	if req.OnDelta != nil && out.Content != "" {
		req.OnDelta(out.Content)
	}
	return out, nil
}

// --- Anthropic Messages API Provider ---

type AnthropicProvider struct {
	name    string
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

func (p *AnthropicProvider) Name() string { return p.name }

func (p *AnthropicProvider) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	maxTok := req.MaxTokens
	if maxTok <= 0 {
		maxTok = 1024
	}
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		switch m.Role {
		case RoleTool:
			msgs = append(msgs, map[string]any{
				"role": "user",
				"content": []map[string]any{{
					"type":        "tool_result",
					"tool_use_id": m.ToolCallID,
					"content":     m.Content,
				}},
			})
		case RoleAssistant:
			if len(m.ToolCalls) > 0 {
				blocks := make([]map[string]any, 0, len(m.ToolCalls)+1)
				if m.Content != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
				}
				for _, tc := range m.ToolCalls {
					var input any
					_ = json.Unmarshal(tc.Arguments, &input)
					if input == nil {
						input = map[string]any{}
					}
					blocks = append(blocks, map[string]any{
						"type":  "tool_use",
						"id":    tc.ID,
						"name":  tc.Name,
						"input": input,
					})
				}
				msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
			} else {
				msgs = append(msgs, map[string]any{"role": "assistant", "content": m.Content})
			}
		default:
			msgs = append(msgs, map[string]any{"role": "user", "content": m.Content})
		}
	}

	body := map[string]any{
		"model":      p.model,
		"max_tokens": maxTok,
		"messages":   msgs,
	}
	if req.System != "" {
		body["system"] = req.System
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			tools = append(tools, map[string]any{
				"name":         td.Name,
				"description":  td.Description,
				"input_schema": td.Parameters,
			})
		}
		body["tools"] = tools
	}

	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/messages", bytes.NewReader(raw))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, fmt.Errorf("anthropic %s (%d): %s", p.name, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	var parsed struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return ChatResponse{}, err
	}

	var textParts []string
	var calls []ToolCall
	for _, block := range parsed.Content {
		switch block.Type {
		case "text":
			textParts = append(textParts, block.Text)
		case "tool_use":
			calls = append(calls, ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: block.Input,
			})
		}
	}
	out := ChatResponse{
		Content:   strings.Join(textParts, ""),
		ToolCalls: calls,
		Model:     p.model,
	}
	if req.OnDelta != nil && out.Content != "" {
		req.OnDelta(out.Content)
	}
	return out, nil
}

// --- Google Gemini GenerateContent API Provider ---

type GeminiProvider struct {
	name    string
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

func (p *GeminiProvider) Name() string { return p.name }

func (p *GeminiProvider) Complete(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	contents := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := "user"
		if m.Role == RoleAssistant {
			role = "model"
		}
		parts := []map[string]any{}
		if m.Role == RoleTool {
			parts = append(parts, map[string]any{
				"functionResponse": map[string]any{
					"name":     m.ToolName,
					"response": map[string]any{"result": m.Content},
				},
			})
		} else {
			if m.Content != "" {
				parts = append(parts, map[string]any{"text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var args map[string]any
				_ = json.Unmarshal(tc.Arguments, &args)
				parts = append(parts, map[string]any{
					"functionCall": map[string]any{
						"name": tc.Name,
						"args": args,
					},
				})
			}
		}
		contents = append(contents, map[string]any{"role": role, "parts": parts})
	}

	body := map[string]any{"contents": contents}
	if req.System != "" {
		body["systemInstruction"] = map[string]any{
			"parts": []map[string]any{{"text": req.System}},
		}
	}
	if len(req.Tools) > 0 {
		decls := make([]map[string]any, 0, len(req.Tools))
		for _, td := range req.Tools {
			decls = append(decls, map[string]any{
				"name":        td.Name,
				"description": td.Description,
				"parameters":  td.Parameters,
			})
		}
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:generateContent", p.baseURL, p.model)
	if p.apiKey != "" {
		endpoint += "?key=" + p.apiKey
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return ChatResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, fmt.Errorf("gemini %s (%d): %s", p.name, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return ChatResponse{}, err
	}

	var textParts []string
	var calls []ToolCall
	if len(parsed.Candidates) > 0 {
		for idx, part := range parsed.Candidates[0].Content.Parts {
			if part.Text != "" {
				textParts = append(textParts, part.Text)
			}
			if part.FunctionCall != nil {
				calls = append(calls, ToolCall{
					ID:        fmt.Sprintf("gem-%d", idx),
					Name:      part.FunctionCall.Name,
					Arguments: part.FunctionCall.Args,
				})
			}
		}
	}
	out := ChatResponse{
		Content:   strings.Join(textParts, ""),
		ToolCalls: calls,
		Model:     p.model,
	}
	if req.OnDelta != nil && out.Content != "" {
		req.OnDelta(out.Content)
	}
	return out, nil
}
