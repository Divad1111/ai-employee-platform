package antigravity

import (
	"context"

	"github.com/ai-employee-platform/workstation/internal/tokenusage"
)

type cliUsage struct {
	Input        int64 `json:"input_tokens"`
	Output       int64 `json:"output_tokens"`
	Thinking     int64 `json:"thinking_tokens"`
	Cached       int64 `json:"cache_read_tokens"`
	CachedCompat int64 `json:"cache_read_input_tokens"`
	Total        int64 `json:"total_tokens"`
}

func (s *RealSession) recordUsage(v *cliUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v != nil && v.Cached == 0 {
		v.Cached = v.CachedCompat
	}
	if v == nil || v.Input < 0 || v.Output < 0 || v.Thinking < 0 || v.Cached < 0 || v.Total < 0 || (v.Input == 0 && v.Output == 0 && v.Total == 0) {
		s.missingUsage = true
		return
	}
	s.usage.Provider = "antigravity"
	s.usage.Source = "agy_result"
	s.usage.InputTokens += v.Input
	s.usage.OutputTokens += v.Output
	s.usage.ReasoningOutputTokens += v.Thinking
	s.usage.CachedInputTokens += v.Cached
	s.usage.CacheReadInputTokens += v.Cached
	total := v.Total
	if total == 0 {
		total = v.Input + v.Output
	}
	s.usage.TotalTokens += total
}
func (s *RealSession) LastTokenUsage() *tokenusage.TokenUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.usage
	if !u.HasAny() {
		return nil
	}
	if s.missingUsage {
		u.UsageStatus = tokenusage.StatusPartial
	}
	u.Normalize()
	return &u
}

type UsageProvider struct{}

func (UsageProvider) Name() string { return "antigravity" }
func (UsageProvider) Supports(r tokenusage.AgentRuntime) bool {
	return r == tokenusage.RuntimeAntigravity
}
func (UsageProvider) GetRunUsage(_ context.Context, _ *tokenusage.AgentExecution, s any) (*tokenusage.TokenUsage, error) {
	if reporter, ok := s.(tokenusage.SessionReporter); ok {
		if u := reporter.LastTokenUsage(); u != nil && u.HasAny() {
			return u, nil
		}
	}
	return nil, tokenusage.ErrUsageNotAvailable
}
