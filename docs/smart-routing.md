# Smart Routing policy

Smart Routing is in development. You can preview a project's routing decision. Worker and reviewer launches do not use the policy yet.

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
- All other categories are project-defined. Give each a unique ID of 1–63 lowercase letters, digits, and hyphens, a description, and at least one choice. Choices retain their listed order. Use IDs offered by the named harness, not display names. Use `effort` and `higherEffort` only for effort IDs you want to allow on that model. A choice with `higherEffort` also needs a normal `effort`.

A named category on the request takes precedence over an orchestrator's suggestion. An unknown explicit category is refused; an unknown suggestion resolves to General. The reader refuses malformed files, links, and files over 64 KiB. It never writes the policy or launches anything.

## Preview a route

```sh
ao project route-preview my-project --suggested-category visual-ui --effort-hint higher
ao project route-preview my-project --category general --json
ao call project.route-preview --input '{"id":"my-project","category":"visual-ui"}'
```

Preview checks the registered project and selects the first configured choice supported by saved local model discovery and the model picker's installed-version check. If neither effort is configured, the model's own default applies. Preview can use a successful snapshot while a refresh runs. If no choice can be evaluated, it explains why instead of picking an unapproved model. Use the regular model picker to load or refresh missing catalogs; preview does not refresh them itself.

A manual `--harness`, `--model`, `--effort`, or `--account` pin bypasses routing without validating or changing the pin. The equivalent API is `GET /api/v1/projects/{id}/routing/preview`, available with project read access. The result is a recommendation, not a launch or account-availability guarantee: preview does not classify tasks, check quotas, start a turn, or change project files or sessions.
