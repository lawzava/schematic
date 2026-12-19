package model

import (
	"context"
	"fmt"
)

// LLMCall is one row of the llm_call table: one provider call of the
// edit-time loop (section 7). The table has no foreign key to the op log; the
// link is by change ID.
type LLMCall struct {
	ID int64
	// ChangeID names the changes the call led to: the IDs of every change the
	// loop applied from the call's tool calls, joined by commas (ULIDs hold no
	// comma). It is empty when the call produced no change.
	ChangeID string
	Model    string
	// PromptHash is the hex SHA-256 of the request that was sent.
	PromptHash string
	// Response is the model's answer as JSON text. The caller redacts it; the
	// store keeps what it is given.
	Response  string
	TokensIn  int
	TokensOut int
}

// AddLLMCall appends a row to llm_call and returns its ID.
func (s *Store) AddLLMCall(ctx context.Context, c LLMCall) (int64, error) {
	switch {
	case c.Model == "":
		return 0, fmt.Errorf("%w: llm call needs a model", ErrInvalid)
	case c.PromptHash == "":
		return 0, fmt.Errorf("%w: llm call needs a prompt hash", ErrInvalid)
	case c.Response == "":
		return 0, fmt.Errorf("%w: llm call needs a response", ErrInvalid)
	case c.TokensIn < 0 || c.TokensOut < 0:
		return 0, fmt.Errorf("%w: llm call has negative token counts", ErrInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	r, err := s.db.ExecContext(ctx, `INSERT INTO llm_call (change_id, model, prompt_hash, response, tokens_in, tokens_out)
		VALUES (?, ?, ?, ?, ?, ?)`, c.ChangeID, c.Model, c.PromptHash, c.Response, c.TokensIn, c.TokensOut)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// LLMCalls returns the oldest limit rows of llm_call in insertion order.
func (s *Store) LLMCalls(ctx context.Context, limit int) ([]LLMCall, error) {
	if limit < 1 {
		return nil, fmt.Errorf("%w: limit must be positive", ErrInvalid)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, change_id, model, prompt_hash, response, COALESCE(tokens_in,0), COALESCE(tokens_out,0)
		FROM llm_call ORDER BY id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LLMCall{}
	for rows.Next() {
		var c LLMCall
		if err := rows.Scan(&c.ID, &c.ChangeID, &c.Model, &c.PromptHash, &c.Response, &c.TokensIn, &c.TokensOut); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
