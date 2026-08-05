# CLAUDE.md

## Agent skills

### Issue tracker

Issues and specs live as local markdown under
`.scratch/<feature-slug>/`. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five-role vocabulary (`needs-triage`, `needs-info`,
`ready-for-agent`, `ready-for-human`, `wontfix`). See
`docs/agents/triage-labels.md`.

### Domain docs

Single-context — `CONTEXT.md` plus `docs/adr/` at the repo root. See
`docs/agents/domain.md`.

## Development workflow

Verify locally with `scripts/verify.sh`, one worktree per ticket, and
push tickets in batches so each batch is one pull request and one CI
run. See `docs/agents/dev-workflow.md`.
