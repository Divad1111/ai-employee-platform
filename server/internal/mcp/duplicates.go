package mcp

import (
	"context"
	"slices"
	"strings"
	"time"
)

type CredentialDuplicates struct {
	Checked     int              `json:"checked"`
	Unavailable int              `json:"unavailable"`
	Groups      []DuplicateGroup `json:"groups"`
}

type DuplicateGroup struct {
	Provider      string   `json:"provider"`
	OwnerIDs      []string `json:"owner_ids"`
	CredentialIDs []string `json:"credential_ids"`
}

// Compare only usable personal records, within the same provider. The caller
// cannot submit candidate values or choose arbitrary vault references.
func (s *Service) CredentialDuplicates(ctx context.Context) (*CredentialDuplicates, error) {
	items, err := s.ListCredentials(ctx, OwnerTypeUser, "")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	selected := make([]*Credential, 0, len(items))
	refs := make([]string, 0, len(items))
	for _, c := range items {
		if c.OwnerType != OwnerTypeUser || c.OwnerID == "" || c.Status != StatusActive ||
			(c.ExpiresAt != nil && !c.ExpiresAt.After(now)) {
			continue
		}
		selected = append(selected, c)
		refs = append(refs, c.SecretRef)
	}
	type groupKey struct {
		provider string
		label    int
	}
	buckets := make(map[groupKey][]*Credential)
	report := &CredentialDuplicates{Groups: []DuplicateGroup{}}
	for i, label := range s.secretMgr.EqualityClasses(refs) {
		if label == 0 {
			report.Unavailable++
			continue
		}
		report.Checked++
		c := selected[i]
		key := groupKey{strings.ToLower(strings.TrimSpace(c.Provider)), label}
		buckets[key] = append(buckets[key], c)
	}
	for key, records := range buckets {
		if len(records) < 2 {
			continue
		}
		g := DuplicateGroup{Provider: key.provider}
		for _, c := range records {
			g.OwnerIDs = append(g.OwnerIDs, c.OwnerID)
			g.CredentialIDs = append(g.CredentialIDs, c.ID)
		}
		slices.Sort(g.OwnerIDs)
		g.OwnerIDs = slices.Compact(g.OwnerIDs)
		slices.Sort(g.CredentialIDs)
		report.Groups = append(report.Groups, g)
	}
	slices.SortFunc(report.Groups, func(a, b DuplicateGroup) int {
		if n := len(b.OwnerIDs) - len(a.OwnerIDs); n != 0 {
			return n
		}
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.CredentialIDs[0], b.CredentialIDs[0])
	})
	return report, nil
}
