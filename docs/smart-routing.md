# Smart Routing policy

Smart Routing is in development. The backend can validate a project's routing policy and resolve a supplied category, but does not yet read it when starting a worker or a reviewer.

## Project file

The source is `.ao/routing.yaml` under the registered project root, not under a worker's separate worktree. A missing file defines only **Fast** and **General** and does not change the project's worker defaults.

```yaml
version: 1
categories:
  - id: general
    choices:
      - harness: codex
        model: gpt-6.2-sol
      - harness: claude-code
        model: opus
  - id: visual-ui
    description: Match a mockup or improve layout and interaction, not every frontend fix.
    choices:
      - harness: codex
        model: gpt-6.3-astra
        effort: low
        higherEffort: medium
```

- **Fast** is for bounded, low-risk work with a clear check. Without configured choices, it resolves to General.
- **General** is the default. Without choices it leaves the project's worker defaults in place.
- All other categories are project-defined. Give each a unique ID of 1–63 lowercase letters, digits, and hyphens, a description, and at least one choice. Choices retain their listed order. Use IDs offered by the named harness, not display names. Use `effort` and `higherEffort` only for effort IDs you want to allow on that model. The policy reader does not infer effort or check account availability.

A named category on the request takes precedence over an orchestrator's suggestion. An unknown explicit category is refused; an unknown suggestion resolves to General. The reader refuses malformed files, links, and files over 64 KiB. It never writes the policy or launches anything.
