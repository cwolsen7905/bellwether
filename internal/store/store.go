// Package store records Bellwether's conversations, ratings and gaps. Visitors are anonymous:
// a conversation belongs to the hash of a random token the browser keeps in localStorage, so a
// visitor can only continue or rate their own chats, and no raw IP or token is stored.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

var ErrNotFound = errors.New("not found")

type Message struct {
	ID             int64
	ConversationID int64
	Role           string // user | assistant
	Content        string
	Tools          []string
	Model          string
	InputTokens    int
	OutputTokens   int
	Rounds         int
	DurationMS     int
	Fallback       bool
	CreatedAt      time.Time
}

type Gap struct {
	ConversationID int64
	MessageID      int64
	Question       string
	Missing        string
	Project        string
	IssueTitle     string
	IssueBody      string
	PagePath       string
}

type Feedback struct {
	MessageID int64
	Rating    int // 1 or -1
	Reason    string
	Note      string
}

type Store interface {
	// Conversation returns convID when it belongs to session, or starts a new conversation.
	Conversation(ctx context.Context, session string, convID int64, pagePath string) (int64, error)
	History(ctx context.Context, convID int64, limit int) ([]Message, error)
	// Transcript returns a conversation's messages, oldest first, only to the session that owns it.
	Transcript(ctx context.Context, session string, convID int64, limit int) ([]Message, error)
	Add(ctx context.Context, m *Message) error
	AddGap(ctx context.Context, g *Gap) error
	Rate(ctx context.Context, session string, f Feedback) error
	Purge(ctx context.Context, before time.Time) (int64, error)
}

// HashSession is what is stored in place of the browser's token.
func HashSession(s string) string {
	h := sha256.Sum256([]byte("bellwether-session:" + s))
	return hex.EncodeToString(h[:])
}

// FeedbackReasons is the closed list a thumbs-down may give (Vee's list, for a docs bot).
var FeedbackReasons = map[string]bool{
	"wrong": true, "broken_link": true, "misunderstood": true, "not_covered": true, "too_long": true, "other": true,
}

// ---- in memory: local development, and before the database exists ----

type Memory struct {
	mu    sync.Mutex
	convs map[int64]memConv
	msgs  []Message
	gaps  []Gap
	rates map[int64]Feedback
	next  int64
}

type memConv struct {
	session string
	last    time.Time
}

func NewMemory() *Memory {
	return &Memory{convs: map[int64]memConv{}, rates: map[int64]Feedback{}}
}

func (m *Memory) Conversation(_ context.Context, session string, id int64, _ string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := HashSession(session)
	if c, ok := m.convs[id]; ok && c.session == h {
		return id, nil
	}
	m.next++
	m.convs[m.next] = memConv{h, time.Now()}
	return m.next, nil
}

func (m *Memory) History(_ context.Context, id int64, limit int) ([]Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Message
	for _, msg := range m.msgs {
		if msg.ConversationID == id {
			out = append(out, msg)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *Memory) Transcript(ctx context.Context, session string, id int64, limit int) ([]Message, error) {
	m.mu.Lock()
	c, ok := m.convs[id]
	m.mu.Unlock()
	if !ok || c.session != HashSession(session) {
		return nil, ErrNotFound
	}
	return m.History(ctx, id, limit)
}

func (m *Memory) Add(_ context.Context, msg *Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	msg.ID, msg.CreatedAt = m.next, time.Now()
	m.msgs = append(m.msgs, *msg)
	return nil
}

func (m *Memory) AddGap(_ context.Context, g *Gap) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gaps = append(m.gaps, *g)
	return nil
}

func (m *Memory) Rate(_ context.Context, session string, f Feedback) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := HashSession(session)
	for _, msg := range m.msgs {
		if msg.ID == f.MessageID && msg.Role == "assistant" && m.convs[msg.ConversationID].session == h {
			m.rates[f.MessageID] = f
			return nil
		}
	}
	return ErrNotFound
}

func (m *Memory) Purge(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := m.msgs[:0]
	var n int64
	for _, msg := range m.msgs {
		if msg.CreatedAt.Before(before) {
			n++
			continue
		}
		keep = append(keep, msg)
	}
	m.msgs = keep
	return n, nil
}

// Gaps returns what was recorded (tests and local development).
func (m *Memory) Gaps() []Gap {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Gap(nil), m.gaps...)
}
