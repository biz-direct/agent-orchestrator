package daemon

import (
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/usagelimit"
)

// Session Manager must move and message sessions for the recovery, or
// wireUsageLimitRecovery would quietly wire nothing.
var _ usagelimit.Sessions = (*sessionmanager.Manager)(nil)
