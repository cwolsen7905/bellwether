package store

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

type Postgres struct{ db *pgxpool.Pool }

// OpenPostgres connects and creates the tables if they are missing (the schema is idempotent).
func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Postgres{db}, nil
}

func (p *Postgres) Close() { p.db.Close() }

func (p *Postgres) Conversation(ctx context.Context, session string, id int64, pagePath string) (int64, error) {
	h := HashSession(session)
	if id > 0 {
		var got int64
		err := p.db.QueryRow(ctx,
			`UPDATE bellwether_conversations SET last_message_at = now() WHERE id = $1 AND session_hash = $2 RETURNING id`,
			id, h).Scan(&got)
		if err == nil {
			return got, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
	}
	err := p.db.QueryRow(ctx,
		`INSERT INTO bellwether_conversations (session_hash, page_path) VALUES ($1, $2) RETURNING id`,
		h, pagePath).Scan(&id)
	return id, err
}

func (p *Postgres) History(ctx context.Context, id int64, limit int) ([]Message, error) {
	rows, err := p.db.Query(ctx, `SELECT id, role, content FROM (
		SELECT id, role, content FROM bellwether_messages WHERE conversation_id = $1 ORDER BY id DESC LIMIT $2
	) t ORDER BY id`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m := Message{ConversationID: id}
		if err := rows.Scan(&m.ID, &m.Role, &m.Content); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (p *Postgres) Transcript(ctx context.Context, session string, id int64, limit int) ([]Message, error) {
	var owned bool
	err := p.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bellwether_conversations WHERE id = $1 AND session_hash = $2)`,
		id, HashSession(session)).Scan(&owned)
	if err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrNotFound
	}
	return p.History(ctx, id, limit)
}

func (p *Postgres) Add(ctx context.Context, m *Message) error {
	if m.Tools == nil {
		m.Tools = []string{}
	}
	return p.db.QueryRow(ctx, `INSERT INTO bellwether_messages
		(conversation_id, role, content, tools, model, input_tokens, output_tokens, rounds, duration_ms, fallback)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id, created_at`,
		m.ConversationID, m.Role, m.Content, m.Tools, m.Model, m.InputTokens, m.OutputTokens, m.Rounds, m.DurationMS, m.Fallback,
	).Scan(&m.ID, &m.CreatedAt)
}

func (p *Postgres) AddGap(ctx context.Context, g *Gap) error {
	var msgID *int64
	if g.MessageID > 0 {
		msgID = &g.MessageID
	}
	_, err := p.db.Exec(ctx, `INSERT INTO bellwether_gaps
		(conversation_id, message_id, question, missing, project, issue_title, issue_body, page_path)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		g.ConversationID, msgID, g.Question, g.Missing, g.Project, g.IssueTitle, g.IssueBody, g.PagePath)
	return err
}

func (p *Postgres) Rate(ctx context.Context, session string, f Feedback) error {
	tag, err := p.db.Exec(ctx, `UPDATE bellwether_messages m
		SET rating = $1, rating_reason = NULLIF($2, ''), rating_note = NULLIF($3, ''), rated_at = now()
		FROM bellwether_conversations c
		WHERE m.id = $4 AND m.role = 'assistant' AND c.id = m.conversation_id AND c.session_hash = $5`,
		f.Rating, f.Reason, f.Note, f.MessageID, HashSession(session))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Purge deletes conversations idle since before (messages go with them) and old gaps.
func (p *Postgres) Purge(ctx context.Context, before time.Time) (int64, error) {
	tag, err := p.db.Exec(ctx, `DELETE FROM bellwether_conversations WHERE last_message_at < $1`, before)
	if err != nil {
		return 0, err
	}
	if _, err := p.db.Exec(ctx, `DELETE FROM bellwether_gaps WHERE created_at < $1`, before); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
