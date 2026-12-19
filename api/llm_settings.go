package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/openai"
	"github.com/lawzava/schematic/model"
)

// LLMConfig is operator-owned. No prompt or browser setting can override it.
type LLMConfig struct {
	APIKey         llm.Secret
	Model          string
	BudgetPath     string
	DailyCalls     int        // zero defaults to 100; negative disables spending
	WorkspaceLimit func() int // optional tighter, live cap; zero blocks calls
	Secrets        func() []string
	Fake           llm.Provider // scripted development and test model only
	Transport      http.RoundTripper
}

func (s *server) getLLMSettings(w http.ResponseWriter, _ *http.Request) {
	rt := s.llm
	remaining, limit := rt.budget.allowance()
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": rt.provider != nil, "model": rt.model,
		"remaining": remaining, "limit": limit,
	})
}

// Only fixed errors cross into the runner, its call log and prompt events.
type operatorProvider struct{ *openai.Provider }

var errProvider = errors.New("model request failed")

func (p operatorProvider) Turn(ctx context.Context, req llm.Request, delta func(llm.Delta)) (*llm.Result, error) {
	req.MaxOutputTokens = 4096
	res, err := p.Provider.Turn(ctx, req, delta)
	if err == nil {
		return res, nil
	}
	for _, safe := range []error{
		context.Canceled, context.DeadlineExceeded, llm.ErrUsageLimit,
		llm.ErrIncomplete, llm.ErrUnsupported, errDailyLimit, openai.ErrInputLimit,
	} {
		if errors.Is(err, safe) {
			return nil, safe
		}
	}
	return nil, errProvider
}

func (s *server) promptSecrets(ctx context.Context, project string) ([]llm.Secret, *llm.Guard, error) {
	c := s.cfg.LLM
	vals := []string{c.APIKey.Reveal()}
	// Re-read project secrets for each prompt (M4.6, M12). As with process
	// secrets, skip short values that would block ordinary words.
	projectSecrets, err := s.cfg.Model.EnvSecrets(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	for _, v := range projectSecrets {
		if len(v) >= 6 {
			vals = append(vals, v)
		}
	}
	if c.Secrets != nil {
		vals = append(vals, c.Secrets()...)
	}
	secrets := make([]llm.Secret, 0, len(vals))
	for _, v := range vals {
		if v != "" {
			secrets = append(secrets, llm.Secret(v))
		}
	}
	return secrets, llm.NewGuard(vals...), nil
}

func operatorModel(c *LLMConfig) string {
	if c.Fake != nil {
		return "fake-model"
	}
	m := strings.TrimSpace(c.Model)
	if m == "" || len(m) > 200 || strings.ContainsAny(m, "\n\r\x00") || (c.APIKey != "" && strings.Contains(m, c.APIKey.Reveal())) {
		return "gpt-5.4-mini"
	}
	return m
}

// userActorOr400 checks the request's actor the way the change endpoint does:
// only the person at the canvas, with a session. It writes the answer and
// returns false when the actor is not acceptable.
func userActorOr400(w http.ResponseWriter, a model.Actor) bool {
	switch a.Type {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can do this", nil)
		return false
	case model.ActorUser:
		if a.Session == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session", nil)
			return false
		}
		return true
	}
	writeCoded(w, http.StatusBadRequest, "invalid", "this needs a user actor", nil)
	return false
}

func (s *server) routeLLM(mux *http.ServeMux) {
	s.llm.budget.workspaceLimit = s.cfg.LLM.WorkspaceLimit
	mux.HandleFunc("GET /api/llm/settings", s.getLLMSettings)
	mux.HandleFunc("POST /api/projects/{project}/prompt", s.postPrompt)
	mux.HandleFunc("GET /api/projects/{project}/proposals", s.getProposals)
	mux.HandleFunc("POST /api/projects/{project}/proposals/{id}/accept", s.acceptProposal)
	mux.HandleFunc("POST /api/projects/{project}/proposals/{id}/dismiss", s.dismissProposal)
}
