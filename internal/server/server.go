// Package server is Bellwether's HTTP API: a streamed chat endpoint, feedback, and a status
// check the page uses to say whether Bellwether is awake.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ubixsys/ubixbellwether/internal/bot"
	"github.com/ubixsys/ubixbellwether/internal/llm"
	"github.com/ubixsys/ubixbellwether/internal/store"
)

const (
	MaxQuestion    = 1000 // characters
	MaxHistory     = 12   // messages of earlier context sent to the model
	MaxTurns       = 40   // messages in one conversation before the visitor must start a new one
	QueueWait      = 20 * time.Second
	statusCacheFor = 10 * time.Second
)

type Checker interface {
	Check(ctx context.Context) llm.Status
}

type Server struct {
	Bot     *bot.Bot
	Store   store.Store
	Model   Checker
	ModelID string
	Log     *slog.Logger
	Limits  *Limiter

	slots chan struct{} // the GPU's slots may be shared with other work: take at most cap(slots)

	mu         sync.Mutex
	status     llm.Status
	statusAt   time.Time
	salt       []byte
	saltDay    string
	answerHook func() // tests
}

func New(b *bot.Bot, st store.Store, model Checker, modelID string, maxConcurrent int, log *slog.Logger) *Server {
	return &Server{Bot: b, Store: st, Model: model, ModelID: modelID, Log: log,
		Limits: NewLimiter(6, time.Minute, 100), slots: make(chan struct{}, maxConcurrent)}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/ask/status", s.handleStatus)
	mux.HandleFunc("POST /api/ask/chat", s.handleChat)
	mux.HandleFunc("POST /api/ask/feedback", s.handleFeedback)
	mux.HandleFunc("POST /api/ask/conversation", s.handleConversation)
	return mux
}

// modelStatus is cached so a page full of visitors does not poll llama-swap.
func (s *Server) modelStatus(ctx context.Context) llm.Status {
	s.mu.Lock()
	if time.Since(s.statusAt) < statusCacheFor {
		st := s.status
		s.mu.Unlock()
		return st
	}
	s.mu.Unlock()
	st := s.Model.Check(ctx)
	s.mu.Lock()
	s.status, s.statusAt = st, time.Now()
	s.mu.Unlock()
	return st
}

func publicStatus(st llm.Status) string {
	switch st {
	case llm.StatusReady:
		return "ready"
	case llm.StatusOther:
		return "busy" // the GPU is serving another model; asking would unload it
	default:
		return "offline"
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": publicStatus(s.modelStatus(r.Context())), "model": s.ModelID})
}

type chatRequest struct {
	Session        string `json:"session"`
	ConversationID int64  `json:"conversation_id"`
	Message        string `json:"message"`
	PagePath       string `json:"page_path"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "bad_request", "That request was not valid JSON.")
		return
	}
	req.Message = strings.TrimSpace(req.Message)
	switch {
	case len(req.Session) < 16 || len(req.Session) > 128:
		apiError(w, http.StatusBadRequest, "bad_request", "Missing session.")
		return
	case req.Message == "":
		apiError(w, http.StatusBadRequest, "bad_request", "Ask a question first.")
		return
	case utf8.RuneCountInString(req.Message) > MaxQuestion:
		apiError(w, http.StatusBadRequest, "too_long", "Please keep questions under 1,000 characters.")
		return
	}
	if !strings.HasPrefix(req.PagePath, "/") || len(req.PagePath) > 200 {
		req.PagePath = ""
	}
	if ok, retry := s.Limits.Allow(s.clientKey(r)); !ok {
		w.Header().Set("Retry-After", retry)
		apiError(w, http.StatusTooManyRequests, "rate_limited", "That's a lot of questions at once. Give me a minute.")
		return
	}
	if st := s.modelStatus(r.Context()); st != llm.StatusReady {
		apiError(w, http.StatusServiceUnavailable, publicStatus(st), statusMessage(st))
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-time.After(QueueWait):
		apiError(w, http.StatusServiceUnavailable, "busy", "Bellwether is answering other people right now. Try again in a minute.")
		return
	case <-r.Context().Done():
		return
	}

	ctx := r.Context()
	convID, err := s.Store.Conversation(ctx, req.Session, req.ConversationID, req.PagePath)
	if err != nil {
		s.fail(w, "store", err)
		return
	}
	hist, err := s.Store.History(ctx, convID, MaxTurns)
	if err != nil {
		s.fail(w, "store", err)
		return
	}
	if len(hist) >= MaxTurns {
		apiError(w, http.StatusBadRequest, "conversation_full", "This conversation is long enough that I'd lose track. Start a new one.")
		return
	}
	if len(hist) > MaxHistory {
		hist = hist[len(hist)-MaxHistory:]
	}
	var turns []bot.Turn
	for _, m := range hist {
		turns = append(turns, bot.Turn{Role: m.Role, Content: m.Content})
	}
	if err := s.Store.Add(ctx, &store.Message{ConversationID: convID, Role: "user", Content: req.Message}); err != nil {
		s.fail(w, "store", err)
		return
	}

	sse, ok := newSSE(w)
	if !ok {
		s.fail(w, "stream", errors.New("response writer cannot flush"))
		return
	}
	sse.send("meta", map[string]any{"conversation_id": convID})
	ans, err := s.Bot.Ask(ctx, turns, req.Message, req.PagePath, sse)
	if err != nil {
		s.Log.Error("bellwether.answer_failed", "conversation_id", convID, "err", err.Error())
		sse.send("error", map[string]string{"code": "model_error", "message": "Something went wrong on my side. Try again in a moment."})
		return
	}
	reply := &store.Message{ConversationID: convID, Role: "assistant", Content: ans.Text, Tools: ans.Tools, Model: s.ModelID,
		InputTokens: ans.InputTokens, OutputTokens: ans.OutputTokens, Rounds: ans.Rounds,
		DurationMS: int(ans.Duration.Milliseconds()), Fallback: ans.Fallback}
	// Record even if the visitor has gone: use a context that outlives the request.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.Store.Add(bg, reply); err != nil {
		s.Log.Error("bellwether.store_failed", "err", err.Error())
	}
	if g := ans.Gap; g != nil {
		if err := s.Store.AddGap(bg, &store.Gap{ConversationID: convID, MessageID: reply.ID, Question: g.Question, Missing: g.Missing,
			Project: g.Project, IssueTitle: g.IssueTitle, IssueBody: g.IssueBody, PagePath: req.PagePath}); err != nil {
			s.Log.Error("bellwether.store_failed", "err", err.Error())
		}
	}
	done := map[string]any{"message_id": reply.ID, "text": ans.Text, "sources": ans.Sources}
	if ans.Gap != nil && ans.Gap.IssueURL != "" {
		done["issue"] = map[string]string{"url": ans.Gap.IssueURL, "project": ans.Gap.Project, "title": ans.Gap.IssueTitle}
	}
	sse.send("done", done)

	// One line per answer, Vee's usage-log shape, for fluent-bit. No question text: logs outlive
	// the 90-day purge the privacy page promises, so the words stay in the database only.
	s.Log.Info("bellwether.answer",
		"conversation_id", convID, "message_id", reply.ID, "page_path", req.PagePath,
		"question_chars", utf8.RuneCountInString(req.Message), "reply_chars", len(ans.Text),
		"model", s.ModelID, "input_tokens", ans.InputTokens, "output_tokens", ans.OutputTokens,
		"rounds", ans.Rounds, "tools", ans.Tools, "tool_count", len(ans.Tools),
		"sources", len(ans.Sources), "gap", ans.Gap != nil, "issue_drafted", ans.Gap != nil && ans.Gap.IssueURL != "",
		"fallback", ans.Fallback, "duration_ms", ans.Duration.Milliseconds(), "turn", len(hist)/2+1)
	if s.answerHook != nil {
		s.answerHook()
	}
}

// handleConversation returns the visitor's own chat, so the panel can follow them from page
// to page. POST, so the session token never appears in a URL or an access log.
func (s *Server) handleConversation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session        string `json:"session"`
		ConversationID int64  `json:"conversation_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.ConversationID <= 0 {
		apiError(w, http.StatusBadRequest, "bad_request", "No conversation.")
		return
	}
	if ok, retry := s.Limits.Allow(s.clientKey(r) + ":conv"); !ok {
		w.Header().Set("Retry-After", retry)
		apiError(w, http.StatusTooManyRequests, "rate_limited", "Slow down a little.")
		return
	}
	msgs, err := s.Store.Transcript(r.Context(), req.Session, req.ConversationID, MaxTurns)
	if errors.Is(err, store.ErrNotFound) {
		apiError(w, http.StatusNotFound, "not_found", "No such conversation.")
		return
	}
	if err != nil {
		s.fail(w, "store", err)
		return
	}
	type msg struct {
		ID      int64  `json:"id"`
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	out := make([]msg, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, msg{m.ID, m.Role, m.Content})
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation_id": req.ConversationID, "messages": out})
}

type feedbackRequest struct {
	Session   string `json:"session"`
	MessageID int64  `json:"message_id"`
	Rating    int    `json:"rating"`
	Reason    string `json:"reason"`
	Note      string `json:"note"`
}

func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	var req feedbackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		apiError(w, http.StatusBadRequest, "bad_request", "That request was not valid JSON.")
		return
	}
	if (req.Rating != 1 && req.Rating != -1) || (req.Reason != "" && !store.FeedbackReasons[req.Reason]) {
		apiError(w, http.StatusBadRequest, "bad_request", "Unknown rating.")
		return
	}
	if ok, retry := s.Limits.Allow(s.clientKey(r) + ":fb"); !ok {
		w.Header().Set("Retry-After", retry)
		apiError(w, http.StatusTooManyRequests, "rate_limited", "Slow down a little.")
		return
	}
	err := s.Store.Rate(r.Context(), req.Session, store.Feedback{MessageID: req.MessageID, Rating: req.Rating,
		Reason: req.Reason, Note: truncate(strings.TrimSpace(req.Note), 1000)})
	if errors.Is(err, store.ErrNotFound) {
		apiError(w, http.StatusNotFound, "not_found", "No such answer.")
		return
	}
	if err != nil {
		s.fail(w, "store", err)
		return
	}
	s.Log.Info("bellwether.feedback", "message_id", req.MessageID, "rating", req.Rating, "reason", req.Reason, "has_note", req.Note != "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// clientKey identifies a visitor for rate limits only: the IP hashed with a salt that is
// random and replaced every day, held in memory and never stored.
func (s *Server) clientKey(r *http.Request) string {
	ip := r.Header.Get("X-Real-Ip")
	if ip == "" {
		ip, _, _ = strings.Cut(r.Header.Get("X-Forwarded-For"), ",")
	}
	if ip = strings.TrimSpace(ip); ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	s.mu.Lock()
	if day := time.Now().UTC().Format("2006-01-02"); day != s.saltDay {
		s.salt = make([]byte, 32)
		rand.Read(s.salt)
		s.saltDay = day
	}
	salt := s.salt
	s.mu.Unlock()
	h := sha256.Sum256(append(append([]byte{}, salt...), ip...))
	return hex.EncodeToString(h[:12])
}

func statusMessage(st llm.Status) string {
	if st == llm.StatusOther {
		return "Bellwether's GPU is busy with other work right now. The site's pages are the best place to look in the meantime."
	}
	return "Bellwether is asleep: the machine it runs on is offline. The manual is the best place to look in the meantime."
}

func (s *Server) fail(w http.ResponseWriter, where string, err error) {
	s.Log.Error("bellwether.error", "where", where, "err", err.Error())
	apiError(w, http.StatusInternalServerError, "internal", "Something went wrong on my side.")
}

func apiError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"code": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---- server-sent events ----

type sse struct {
	w  http.ResponseWriter
	fl http.Flusher
	mu sync.Mutex
}

func newSSE(w http.ResponseWriter) (*sse, bool) {
	fl, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // ingress-nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	return &sse{w: w, fl: fl}, true
}

func (e *sse) send(event string, v any) {
	b, _ := json.Marshal(v)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.w.Write([]byte("event: " + event + "\ndata: "))
	e.w.Write(b)
	e.w.Write([]byte("\n\n"))
	e.fl.Flush()
}

func (e *sse) Status(t string) { e.send("status", map[string]string{"text": t}) }
func (e *sse) Delta(t string)  { e.send("delta", map[string]string{"text": t}) }
func (e *sse) Reset()          { e.send("reset", map[string]string{}) }
