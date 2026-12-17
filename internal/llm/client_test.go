package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const stream = `data: {"choices":[{"delta":{"reasoning_content":"thinking"}}]}

data: {"choices":[{"delta":{"content":"Hel"}}]}

data: {"choices":[{"delta":{"content":"lo"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a1","function":{"name":"search_manual","arguments":"{\"que"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ry\":\"vault\"}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":7}}

data: [DONE]
`

func TestParseStreamJoinsDeltasAndToolCalls(t *testing.T) {
	var got strings.Builder
	res, err := parseStream(strings.NewReader(stream), func(s string) { got.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "Hello" || got.String() != "Hello" {
		t.Errorf("content %q, streamed %q (reasoning must not leak)", res.Content, got.String())
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Arguments != `{"query":"vault"}` || res.ToolCalls[0].ID != "a1" {
		t.Errorf("tool calls %+v", res.ToolCalls)
	}
	if res.FinishReason != "tool_calls" || res.Usage.PromptTokens != 12 || res.Usage.CompletionTokens != 7 {
		t.Errorf("finish/usage %+v", res)
	}
}

func TestCheckNeverReportsReadyForAnotherModel(t *testing.T) {
	running := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, running)
	}))
	defer srv.Close()
	c := New(srv.URL, "qwen3.8-27b")
	for body, want := range map[string]Status{
		`{"running":[{"model":"qwen3.8-27b","state":"ready"}]}`: StatusReady,
		`{"running":[{"model":"gemma-4-31b","state":"ready"}]}`: StatusOther,
		`{"running":[]}`: StatusOther,
		`{"running":[{"model":"qwen3.8-27b","state":"starting"}]}`: StatusOther,
	} {
		running = body
		if got := c.Check(context.Background()); got != want {
			t.Errorf("%s: got %s want %s", body, got, want)
		}
	}
	srv.Close()
	if got := c.Check(context.Background()); got != StatusOffline {
		t.Errorf("closed server: got %s", got)
	}
}
