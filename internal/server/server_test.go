package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ubixsys/ubixbellwether/internal/bot"
	"github.com/ubixsys/ubixbellwether/internal/config"
	"github.com/ubixsys/ubixbellwether/internal/corpus"
	"github.com/ubixsys/ubixbellwether/internal/llm"
	"github.com/ubixsys/ubixbellwether/internal/store"
)

type checker llm.Status

func (c checker) Check(context.Context) llm.Status { return llm.Status(c) }

type model struct{}

func (model) Chat(_ context.Context, msgs []llm.Message, _ []llm.Tool, onDelta func(string)) (*llm.Result, error) {
	onDelta("Hello ")
	onDelta("there.")
	return &llm.Result{Content: "Hello there.", Usage: llm.Usage{PromptTokens: 10, CompletionTokens: 2}}, nil
}

type emptyCorpus struct{}

func (emptyCorpus) Search(string, int) []corpus.Hit    { return nil }
func (emptyCorpus) Get(string) (*corpus.Section, bool) { return nil, false }
func (emptyCorpus) HasPath(string) bool                { return false }
func (emptyCorpus) HasAnchor(string, string) bool      { return false }

func newServer(st llm.Status) (*Server, *bytes.Buffer, *store.Memory) {
	var logs bytes.Buffer
	mem := store.NewMemory()
	s := New(&bot.Bot{Model: model{}, Corpus: emptyCorpus{}, Config: &config.Config{Site: config.Site{Name: "Test", URL: "https://docs.example.com"}}}, mem, checker(st), "qwen3.8-27b", 1,
		slog.New(slog.NewJSONHandler(&logs, nil)))
	return s, &logs, mem
}

const session = "0123456789abcdef0123"

func post(h http.Handler, path string, body any, ip string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("X-Real-Ip", ip)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func events(body string) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		var name string
		var data map[string]any
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			}
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				json.Unmarshal([]byte(v), &data)
			}
		}
		out[name] = append(out[name], data)
	}
	return out
}

func TestChatStreamsRecordsAndLogs(t *testing.T) {
	s, logs, _ := newServer(llm.StatusReady)
	h := s.Handler()
	rec := post(h, "/api/ask/chat", chatRequest{Session: session, Message: "what is uBixVault?", PagePath: "/ubixvault/"}, "1.2.3.4")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	ev := events(rec.Body.String())
	if len(ev["delta"]) != 2 || ev["done"][0]["text"] != "Hello there." {
		t.Fatalf("events %+v", ev)
	}
	conv := ev["meta"][0]["conversation_id"].(float64)
	msgID := ev["done"][0]["message_id"].(float64)

	line := logs.String()
	for _, want := range []string{`"msg":"bellwether.answer"`, `"input_tokens":10`, `"page_path":"/ubixvault/"`} {
		if !strings.Contains(line, want) {
			t.Errorf("usage log lacks %s: %s", want, line)
		}
	}
	if strings.Contains(line, "1.2.3.4") || strings.Contains(line, "what is uBixVault") {
		t.Error("the IP or the question text reached the log")
	}

	// The second turn continues the same conversation and sends the first as history.
	rec = post(h, "/api/ask/chat", chatRequest{Session: session, ConversationID: int64(conv), Message: "and?"}, "1.2.3.4")
	if got := events(rec.Body.String())["meta"][0]["conversation_id"].(float64); got != conv {
		t.Errorf("new conversation %v, want %v", got, conv)
	}

	// The transcript comes back to its owner only.
	rec = post(h, "/api/ask/conversation", map[string]any{"session": session, "conversation_id": int64(conv)}, "1.2.3.4")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "what is uBixVault?") || !strings.Contains(rec.Body.String(), `"role":"assistant"`) {
		t.Errorf("transcript: %d %s", rec.Code, rec.Body)
	}
	if rec := post(h, "/api/ask/conversation", map[string]any{"session": "someone-else-entirely", "conversation_id": int64(conv)}, "9.9.9.9"); rec.Code != 404 {
		t.Errorf("stranger got the transcript: %d", rec.Code)
	}

	// Feedback: the owner may rate, nobody else may.
	if rec := post(h, "/api/ask/feedback", feedbackRequest{Session: "someone-else-entirely", MessageID: int64(msgID), Rating: -1}, "9.9.9.9"); rec.Code != 404 {
		t.Errorf("stranger rated: %d", rec.Code)
	}
	if rec := post(h, "/api/ask/feedback", feedbackRequest{Session: session, MessageID: int64(msgID), Rating: -1, Reason: "nonsense"}, "1.2.3.4"); rec.Code != 400 {
		t.Errorf("unknown reason accepted: %d", rec.Code)
	}
	if rec := post(h, "/api/ask/feedback", feedbackRequest{Session: session, MessageID: int64(msgID), Rating: -1, Reason: "wrong"}, "1.2.3.4"); rec.Code != 200 {
		t.Errorf("owner rating: %d %s", rec.Code, rec.Body)
	}
}

func TestChatRefusesWhenTheModelIsNotOurs(t *testing.T) {
	for st, code := range map[llm.Status]string{llm.StatusOther: "busy", llm.StatusOffline: "offline"} {
		s, _, _ := newServer(st)
		rec := post(s.Handler(), "/api/ask/chat", chatRequest{Session: session, Message: "hi"}, "1.1.1.1")
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), `"code":"`+code+`"`) {
			t.Errorf("%s: %d %s", st, rec.Code, rec.Body)
		}
	}
}

func TestChatValidatesAndRateLimits(t *testing.T) {
	s, _, _ := newServer(llm.StatusReady)
	h := s.Handler()
	if rec := post(h, "/api/ask/chat", chatRequest{Session: "short", Message: "hi"}, "1.1.1.1"); rec.Code != 400 {
		t.Errorf("short session: %d", rec.Code)
	}
	if rec := post(h, "/api/ask/chat", chatRequest{Session: session, Message: strings.Repeat("x", MaxQuestion+1)}, "1.1.1.1"); rec.Code != 400 {
		t.Errorf("long question: %d", rec.Code)
	}
	s.Limits = NewLimiter(2, time.Hour, 100)
	for i := 0; i < 2; i++ {
		if rec := post(h, "/api/ask/chat", chatRequest{Session: session, Message: "hi"}, "5.5.5.5"); rec.Code != 200 {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
	}
	rec := post(h, "/api/ask/chat", chatRequest{Session: session, Message: "hi"}, "5.5.5.5")
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("third request: %d", rec.Code)
	}
	if rec := post(h, "/api/ask/chat", chatRequest{Session: session, Message: "hi"}, "6.6.6.6"); rec.Code != 200 {
		t.Errorf("another visitor was limited: %d", rec.Code)
	}
}

func TestStatus(t *testing.T) {
	s, _, _ := newServer(llm.StatusOffline)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ask/status", nil))
	b, _ := io.ReadAll(rec.Body)
	if !strings.Contains(string(b), `"status":"offline"`) {
		t.Errorf("%s", b)
	}
}

func TestLimiterRefillsAndCapsDaily(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	l := NewLimiter(1, time.Minute, 2)
	l.now = func() time.Time { return now }
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("first")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("burst exceeded")
	}
	now = now.Add(time.Minute)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("refill")
	}
	now = now.Add(time.Hour)
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("daily cap exceeded")
	}
	now = now.Add(24 * time.Hour)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("new day")
	}
}
