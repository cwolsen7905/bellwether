// Package llm is a small streaming client for an OpenAI-compatible chat endpoint
// (llama-swap in front of llama-server, or any server with tool calling).
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

// Result is one round's complete reply.
type Result struct {
	Content      string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

type Client struct {
	BaseURL   string // e.g. http://llama-swap:8080
	Model     string
	Reasoning string // passed to the chat template as reasoning_effort; "" leaves the server default
	MaxTokens int
	HTTP      *http.Client
}

func New(baseURL, model string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		Model:     model,
		Reasoning: "low",
		MaxTokens: 1500,
		HTTP:      &http.Client{Timeout: 3 * time.Minute},
	}
}

// Chat streams one completion. onDelta receives answer text as it arrives (never reasoning).
func (c *Client) Chat(ctx context.Context, msgs []Message, tools []Tool, onDelta func(string)) (*Result, error) {
	body := map[string]any{
		"model":          c.Model,
		"messages":       msgs,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
		"max_tokens":     c.MaxTokens,
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if c.Reasoning != "" {
		body["chat_template_kwargs"] = map[string]any{"reasoning_effort": c.Reasoning}
	}
	buf, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return nil, fmt.Errorf("model server: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return parseStream(resp.Body, onDelta)
}

type chunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage `json:"usage"`
}

func parseStream(r io.Reader, onDelta func(string)) (*Result, error) {
	res := &Result{}
	var content strings.Builder
	calls := map[int]*ToolCall{}
	order := []int{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var ch chunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return nil, fmt.Errorf("bad stream chunk: %w", err)
		}
		if ch.Usage != nil {
			res.Usage = *ch.Usage
		}
		for _, choice := range ch.Choices {
			if d := choice.Delta.Content; d != "" {
				content.WriteString(d)
				if onDelta != nil {
					onDelta(d)
				}
			}
			for _, tc := range choice.Delta.ToolCalls {
				call, ok := calls[tc.Index]
				if !ok {
					call = &ToolCall{Type: "function"}
					calls[tc.Index] = call
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				call.Function.Name += tc.Function.Name
				call.Function.Arguments += tc.Function.Arguments
			}
			if choice.FinishReason != nil {
				res.FinishReason = *choice.FinishReason
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	res.Content = content.String()
	for _, i := range order {
		res.ToolCalls = append(res.ToolCalls, *calls[i])
	}
	return res, nil
}

// Status says whether the model can take a request without llama-swap loading something.
type Status string

const (
	StatusReady   Status = "ready"   // our model is loaded
	StatusOther   Status = "other"   // another model is loaded: asking would swap it out
	StatusOffline Status = "offline" // the server cannot be reached (the laptop is asleep)
)

// Check asks llama-swap which model is running. Bellwether never makes it swap: the GPU is
// often shared with other work (coding agents, say), and a swap would unload their model.
func (c *Client) Check(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/running", nil)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return StatusOffline
	}
	defer resp.Body.Close()
	var r struct {
		Running []struct {
			Model string `json:"model"`
			State string `json:"state"`
		} `json:"running"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&r) != nil {
		return StatusOffline
	}
	for _, m := range r.Running {
		if m.Model == c.Model && m.State == "ready" {
			return StatusReady
		}
	}
	return StatusOther
}
