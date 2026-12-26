---
name: upstream-sync
description: Bring upstream OrchestratorInc/agent-orchestrator into this fork (biz-direct/agent-orchestrator). Push an upstream snapshot branch and write an incoming-changes report, take the human's picks, merge all of upstream on a draft PR, apply the fork's opt-outs, record them in FORK_DECISIONS.md, prove the result locally and hand it to the human to try and approve. Use whenever asked to sync, update from, or report on upstream.
---

# Upstream sync

Read and follow [`../../../.agents/skills/upstream-sync/SKILL.md`](../../../.agents/skills/upstream-sync/SKILL.md) completely before fetching, pushing, merging or reporting anything. That file is the canonical cross-agent workflow for this repository.

Every sync keeps Orchestrator Cloud off and hidden and reports any new upstream Cloud surface (sign-in entry points, Cloud settings pages, new control-plane defaults or calls) in its feature list; the canonical skill says how.
