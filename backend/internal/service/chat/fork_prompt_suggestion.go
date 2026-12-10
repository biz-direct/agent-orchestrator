package chat

import "context"

// suggestNextMessageEnabled is the fork's gate on upstream #6575 and #10676:
// while the "Suggest next message" setting is off (the default), AO makes no
// suggestion model call and does not ask Claude Code to write suggestions.
func (s *Service) suggestNextMessageEnabled(ctx context.Context) bool {
	return s.suggestNextMessage != nil && s.suggestNextMessage(ctx)
}
