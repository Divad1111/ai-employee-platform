package collector

import "context"

// ClearBotWebhook removes only the outgoing bot credential. Callers must ensure
// offline exclusive vault access. Other channels, switches and history stay intact.
func (s *Service) ClearBotWebhook(ctx context.Context, owner string) (bool, error) {
	p, err := s.Profile(ctx, owner)
	if err != nil {
		return false, err
	}
	c, err := s.credentials(ctx, p)
	if err != nil {
		return false, err
	}
	if c.BotWebhook == "" {
		return false, nil
	}
	c.BotWebhook = ""
	if err = s.saveProfile(ctx, p, &c); err != nil {
		return false, err
	}
	return true, nil
}
