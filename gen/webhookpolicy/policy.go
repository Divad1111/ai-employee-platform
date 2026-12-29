// Package webhookpolicy defines the restricted START_JOB wire contract.
package webhookpolicy

// Older workers reject this unknown provider instead of running unrestricted.
const Provider = "codex-webhook-readonly-v1"
const SessionPrefix = "hook-readonly-"
