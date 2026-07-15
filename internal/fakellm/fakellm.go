// Package fakellm is a dependency-free, offline stand-in for an LLM provider's
// HTTP API, so an agent example can run — and be asserted on — in `go test`
// without a network call or an API key.
//
// A server replays a fixed script of assistant turns (a tool call, then a final
// answer), one per request, which is enough to drive a complete tool-using
// exchange deterministically. The wire format matches the provider's, so a real
// client SDK pointed at the server's URL (e.g. openai-go with
// option.WithBaseURL) talks to it unmodified.
//
// It lives in internal on purpose: it is a test/example aid, not a public API,
// and provider fakes should not become something external code depends on.
// Every example module in this repository can still import it, because the
// internal rule is import-path-based — those modules live under
// github.com/goccy/sheena/ — while code outside the repository cannot.
//
// Only the OpenAI Chat Completions format is implemented today (NewOpenAIServer);
// OpenAI is the first of several provider formats this package is meant to grow.
package fakellm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
)

// ToolCall is the assistant asking to invoke a tool. Arguments is the raw JSON
// object the tool receives (e.g. `{"command":"grep secret ."}`).
type ToolCall struct {
	Name      string
	Arguments string
}

// Turn is one scripted assistant reply. Exactly one field is set: ToolCall to
// request a tool invocation, or Content for a final answer.
type Turn struct {
	ToolCall *ToolCall
	Content  string
}

// OpenAIServer is a fake OpenAI Chat Completions endpoint. Each request consumes
// the next scripted Turn, so a script of {tool call, final answer} plays a
// complete tool-using exchange. It is safe for concurrent use.
type OpenAIServer struct {
	ts *httptest.Server

	mu       sync.Mutex
	turns    []Turn
	next     int
	requests []Request
}

// Request is a captured incoming chat request, for assertions in tests.
type Request struct {
	Model    string
	Messages []Message
}

// Message is a single chat message (subset of the OpenAI schema).
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
}

// NewOpenAIServer starts a fake endpoint that replays turns in order. Call Close
// when done (or defer it in a test). Point a client at URL()+"/v1/chat/completions".
func NewOpenAIServer(turns ...Turn) *OpenAIServer {
	s := &OpenAIServer{turns: turns}
	s.ts = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

// URL is the base URL to configure a client with (no trailing slash).
func (s *OpenAIServer) URL() string { return s.ts.URL }

// Close shuts the server down.
func (s *OpenAIServer) Close() { s.ts.Close() }

// Requests returns the chat requests received so far, in order — useful for
// asserting which tool commands the agent actually issued.
func (s *OpenAIServer) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

func (s *OpenAIServer) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Model    string    `json:"model"`
		Messages []Message `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	s.requests = append(s.requests, Request{Model: req.Model, Messages: req.Messages})
	if s.next >= len(s.turns) {
		s.mu.Unlock()
		http.Error(w, "fakellm: no scripted turn left for this request", http.StatusInternalServerError)
		return
	}
	turn := s.turns[s.next]
	s.next++
	s.mu.Unlock()

	msg := Message{Role: "assistant"}
	finish := "stop"
	if turn.ToolCall != nil {
		finish = "tool_calls"
		msg.ToolCalls = []toolCall{{
			ID:       "call_0",
			Type:     "function",
			Function: function{Name: turn.ToolCall.Name, Arguments: turn.ToolCall.Arguments},
		}}
	} else {
		msg.Content = turn.Content
	}
	resp := response{
		ID:      "chatcmpl-fake",
		Object:  "chat.completion",
		Model:   req.Model,
		Choices: []choice{{Index: 0, Message: msg, FinishReason: finish}},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		return // the client has gone away; nothing to recover here
	}
}

// --- OpenAI wire types (subset) ---

type response struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Model   string   `json:"model"`
	Choices []choice `json:"choices"`
}

type choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

type toolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}

type function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
