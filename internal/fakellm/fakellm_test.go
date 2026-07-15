package fakellm_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/sheena/internal/fakellm"
)

// chatReq is the request body a client sends; a concrete type keeps json.Marshal
// statically safe (no interface fields for errchkjson to flag).
type chatReq struct {
	Model    string            `json:"model"`
	Messages []fakellm.Message `json:"messages"`
}

// post sends one chat request and returns the assistant message from the reply.
func post(t *testing.T, url string, messages []fakellm.Message) fakellm.Message {
	t.Helper()
	body, err := json.Marshal(chatReq{Model: "gpt-x", Messages: messages})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%s body=%s", resp.Status, b)
	}
	var out struct {
		Choices []struct {
			Message      fakellm.Message `json:"message"`
			FinishReason string          `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Choices[0].Message
}

func TestOpenAIServerReplaysTurns(t *testing.T) {
	srv := fakellm.NewOpenAIServer(
		fakellm.Turn{ToolCall: &fakellm.ToolCall{Name: "bash", Arguments: `{"command":"grep secret ."}`}},
		fakellm.Turn{Content: "The secret is 42."},
	)
	defer srv.Close()

	// First request: the model asks for a tool call.
	first := post(t, srv.URL(), []fakellm.Message{{Role: "user", Content: "what is the secret?"}})
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Function.Name != "bash" {
		t.Fatalf("first turn should be a bash tool call, got %+v", first)
	}
	if got := first.ToolCalls[0].Function.Arguments; !strings.Contains(got, "grep secret") {
		t.Errorf("arguments = %q", got)
	}

	// Second request (after feeding back a tool result): the final answer.
	second := post(t, srv.URL(), []fakellm.Message{
		{Role: "user", Content: "what is the secret?"},
		first,
		{Role: "tool", ToolCallID: "call_0", Content: "secret=42"},
	})
	if second.Content != "The secret is 42." || len(second.ToolCalls) != 0 {
		t.Errorf("second turn should be the final answer, got %+v", second)
	}

	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("want 2 captured requests, got %d", n)
	}
	if srv.Requests()[0].Model != "gpt-x" {
		t.Errorf("captured model = %q", srv.Requests()[0].Model)
	}
}

func TestOpenAIServerRunsOutOfTurns(t *testing.T) {
	srv := fakellm.NewOpenAIServer() // no turns scripted
	defer srv.Close()
	body, err := json.Marshal(chatReq{Model: "m", Messages: []fakellm.Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL()+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("out-of-turns should be a 500, got %s", resp.Status)
	}
}

func TestOpenAIServerRejectsBadJSON(t *testing.T) {
	srv := fakellm.NewOpenAIServer(fakellm.Turn{Content: "hi"})
	defer srv.Close()
	resp, err := http.Post(srv.URL()+"/v1/chat/completions", "application/json", strings.NewReader("{not json"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad JSON should be a 400, got %s", resp.Status)
	}
}
