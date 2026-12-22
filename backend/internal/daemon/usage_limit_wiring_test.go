package daemon

import (
	"github.com/aoagents/agent-orchestrator/backend/internal/service/usagelimit"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// Session Manager must move and message sessions for the recovery, or
// wireUsageLimitRecovery would quietly wire nothing.
var _ usagelimit.Sessions = (*sessionmanager.Manager)(nil)
