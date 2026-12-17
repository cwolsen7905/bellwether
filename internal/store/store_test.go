package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// contract runs the same checks on every Store. Postgres runs when BELLWETHER_TEST_DSN is set.
func contract(t *testing.T, s Store) {
	ctx := context.Background()
	a, err := s.Conversation(ctx, "alice", 0, "/ubixvault/")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Conversation(ctx, "alice", a, ""); again != a {
		t.Errorf("owner should continue conversation %d, got %d", a, again)
	}
	if other, _ := s.Conversation(ctx, "mallory", a, ""); other == a {
		t.Error("another session took over the conversation")
	}

	q := &Message{ConversationID: a, Role: "user", Content: "hi"}
	r := &Message{ConversationID: a, Role: "assistant", Content: "hello", Tools: []string{"search_site"}, Model: "m"}
	for _, m := range []*Message{q, r} {
		if err := s.Add(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	h, err := s.History(ctx, a, 10)
	if err != nil || len(h) != 2 || h[0].Content != "hi" || h[1].Content != "hello" {
		t.Fatalf("history %+v %v", h, err)
	}
	if h, _ := s.History(ctx, a, 1); len(h) != 1 || h[0].Content != "hello" {
		t.Errorf("limit should keep the newest: %+v", h)
	}

	if tr, err := s.Transcript(ctx, "alice", a, 10); err != nil || len(tr) != 2 || tr[1].ID != r.ID {
		t.Errorf("owner transcript %+v %v", tr, err)
	}
	if _, err := s.Transcript(ctx, "mallory", a, 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("stranger read the transcript: %v", err)
	}
	if err := s.Rate(ctx, "mallory", Feedback{MessageID: r.ID, Rating: -1}); !errors.Is(err, ErrNotFound) {
		t.Errorf("rating someone else's message: %v", err)
	}
	if err := s.Rate(ctx, "alice", Feedback{MessageID: q.ID, Rating: 1}); !errors.Is(err, ErrNotFound) {
		t.Errorf("rating a user message: %v", err)
	}
	if err := s.Rate(ctx, "alice", Feedback{MessageID: r.ID, Rating: -1, Reason: "wrong", Note: "n"}); err != nil {
		t.Errorf("rate: %v", err)
	}
	if err := s.AddGap(ctx, &Gap{ConversationID: a, MessageID: r.ID, Question: "backups?", Missing: "backup docs", Project: "ubixvault"}); err != nil {
		t.Errorf("gap: %v", err)
	}
	if _, err := s.Purge(ctx, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.History(ctx, a, 10); len(h) != 2 {
		t.Error("purge removed recent messages")
	}
}

func TestMemory(t *testing.T) { contract(t, NewMemory()) }

func TestPostgres(t *testing.T) {
	dsn := os.Getenv("BELLWETHER_TEST_DSN")
	if dsn == "" {
		t.Skip("BELLWETHER_TEST_DSN not set")
	}
	ctx := context.Background()
	p, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := OpenPostgres(ctx, dsn); err != nil {
		t.Fatalf("schema must apply twice: %v", err)
	}
	contract(t, p)
	n, err := p.Purge(ctx, time.Now().Add(time.Hour))
	if err != nil || n < 2 {
		t.Errorf("purge everything: n=%d err=%v", n, err)
	}
}
