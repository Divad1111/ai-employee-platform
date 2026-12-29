package automation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/idgen"
)

const (
	RunPendingReview   = "pending_review"
	RunSecurityBlocked = "security_blocked"
	RunRejected        = "rejected"
)

var ErrReviewConflict = errors.New("记录已处理，或规则已停用或变更，请重新投递")

// Exclude firing timestamps, which change even if a rule is left untouched.
func webhookStamp(a *Automation) string {
	c := *a
	c.LastFiredAt = nil
	c.UpdatedAt = time.Time{}
	raw, _ := json.Marshal(c)
	if strings.Contains(a.Prompt, "payload.jira_url") {
		raw = append(raw, []byte("\x00jira-v1:"+jiraOrigins())...)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (s *Service) auditDelivery(ctx context.Context, r *Run, d *WebhookDelivery, actor, ip string) {
	if s.Audit == nil {
		return
	}
	kind := "USER"
	if actor == "webhook" {
		kind = "SYSTEM"
	}
	s.Audit.Log(ctx, kind, actor, "automation.webhook_security", d.Check.Decision, ip, map[string]string{
		"id": r.AutomationID, "target_type": "automation", "target_id": r.AutomationID, "run_id": r.ID, "source": r.TriggerSource,
		"risk": d.Check.Risk, "reasons": strings.Join(d.Check.Reasons, "、"), "validation": d.Check.Validation,
		"execution": d.Check.Execution, "on_risk": d.Check.OnRisk, "filtered": fmt.Sprint(d.Check.Filtered), "redacted": fmt.Sprint(d.Redacted),
	})
}

// Invalid inputs never persist the raw body or consume a retry key.
func (s *Service) invalidWebhook(ctx context.Context, a *Automation, actor, ip, source string, cause error) {
	now := time.Now().UTC()
	var cfg WebhookConfig
	_ = json.Unmarshal(a.TriggerConfig, &cfg)
	_ = cfg.Security.normalize()
	d := &WebhookDelivery{IP: ip, Time: now.Format(time.RFC3339), Check: WebhookCheck{Risk: "unknown", Decision: "block", Validation: "failed", Execution: cfg.Security.Execution, OnRisk: cfg.Security.OnRisk}}
	b, _ := json.Marshal(d)
	r := &Run{ID: idgen.New("ARUN"), AutomationID: a.ID, Status: RunSecurityBlocked, TriggerSource: source, CreatedAt: now, FinishedAt: &now, Error: cause.Error(), Payload: b}
	s.auditDelivery(ctx, r, d, actor, ip)
	_ = s.Store.SaveRun(ctx, r)
}

func (m *MemoryStore) ClaimReview(_ context.Context, id, automationID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.runs[id]
	if r == nil || r.AutomationID != automationID || r.Status != RunPendingReview {
		return false, nil
	}
	r.Status = RunTriggered
	return true, nil
}

func (p *PostgresStore) ClaimReview(ctx context.Context, id, automationID string) (bool, error) {
	res, err := p.db.ExecContext(ctx, `UPDATE automation_runs SET status=$1 WHERE id=$2 AND automation_id=$3 AND status=$4`, RunTriggered, id, automationID, RunPendingReview)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Service) ReviewWebhook(ctx context.Context, a *Automation, id string, approve bool, actor, ip string) (*Run, error) {
	r, err := s.Store.GetRun(ctx, id)
	if err != nil || r.AutomationID != a.ID || a.TriggerType != TriggerWebhook {
		return nil, ErrNotFound
	}
	var d WebhookDelivery
	if r.Status != RunPendingReview || json.Unmarshal(r.Payload, &d) != nil || d.Check.Decision != "review" {
		return nil, ErrReviewConflict
	}
	if approve && (!a.Enabled || d.RuleStamp != webhookStamp(a)) {
		return nil, ErrReviewConflict
	}
	claimed, err := s.Store.ClaimReview(ctx, id, a.ID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, ErrReviewConflict
	}
	d.Check.Reviewer = actor
	if d.Receipt != nil && d.Receipt.MessageID != "" {
		defer s.finishReviewCard(ctx, a, d.Receipt.MessageID, approve, r)
	}
	if !approve {
		now := time.Now().UTC()
		d.Check.Decision = "rejected"
		r.Status = RunRejected
		r.FinishedAt = &now
		r.Payload, _ = json.Marshal(d)
		s.auditDelivery(ctx, r, &d, actor, ip)
		return r, s.Store.SaveRun(ctx, r)
	}
	d.Check.Decision = "approved"
	r.Status = RunTriggered
	run, _, err := s.Fire(ctx, FireRequest{Automation: a, TriggerSource: r.TriggerSource, Delivery: &d, IdempotencyKey: r.IdempotencyKey, reviewed: r}, actor, ip)
	return run, err
}
