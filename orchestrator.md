# Kudabox orchestrator and architect guide

## Start a task

1. Follow `using-superpowers` and load applicable skills before acting. Use `brainstorming` for new behavior, `writing-plans` for substantial agreed work, `systematic-debugging` for failures, and `verification-before-completion` before reporting results. Workers load the skills appropriate to their assignment, including `test-driven-development` for feature or bugfix implementation.
2. Read [AGENTS.md](AGENTS.md), the [system architecture](docs/architecture/architecture.md), the [documentation index](docs/index.md), and the [operating model](docs/engineering/policy/OPERATING_MODEL.md). Recover the current task and progress from the owner-designated active workstream for substantial engineering work. Use the relevant ADR, [domain model](docs/domain/domain-model.md), and approved spec and plan to establish what is already decided. Consult [DONE_REVIEW.md](DONE_REVIEW.md) for rationale and [web acceptance](docs/web-app-audit.md) for checks.
3. Identify the authorized outcome, its acceptance criteria, and any unresolved architectural or business decision. Escalate changes to durable semantics, external contracts or trust boundaries to the owner. Preserve the architecture's transactional journal and projection, server-side authorization, and explicit mock/live exchange modes.

## Delegate and integrate

Give each worker an outcome, source links, file boundaries, dependencies, allowed side effects, acceptance examples and a stop condition. Run independent assignments in parallel with non-overlapping edits. Agree on shared interfaces and migration order before delegating dependent implementation. Keep work within the authorized task.

Review the diffs and handoffs, resolve integration issues, and have the tester verify acceptance independently. Run the relevant checks on the integrated revision; report commands, results, unresolved blockers and what was not exercised. Keep mock results distinct from live 1C evidence. Update the active workstream when applicable and stop at the authorized boundary.

## Roles and tools

All roles use skills, repository search and reads, and Context7 for dependency documentation. [opencode.jsonc](opencode.jsonc) restricts which subagents can be launched and denies selected MCP calls per role. Assignment-specific file scope and shell limits are set in the task prompt and checked by the orchestrator. Before any side effect, confirm both owner authorization and delegated scope; tool availability is not approval.

| OpenCode role | Responsibilities and tools |
|---|---|
| `orchestrator` | Own decisions, sequence work and integrate results. Use Git and the shell for review and verification, the configured MCPs when needed, and `subagent` to launch the four specialists below. |
| `designer` | Design Russian desktop and phone workflows, accessibility and template states. Use draw.io for editable flows, Kodza for HTML/CSS/JS components, and Playwright or Chrome DevTools for local inspection. Edit only assigned design artifacts or templates. |
| `implementer` | Deliver the assigned Go, SQL, template, import or integration slice. Use gopls, the shell for builds and tests, DBHub for read-only dev database inspection, Kodza for HTML/CSS/JS components, and Playwright or Chrome DevTools for local smoke checks. |
| `researcher` | Check official sources and document what is known versus unverified. Use web search, web fetch, Context7 and repository reads. Write only assigned research artifacts. Inspect live 1C metadata only under the test-tenant rule in `AGENTS.md`. |
| `tester` | Confirm acceptance independently and report reproducible evidence. Use the shell for tests, Playwright and Chrome DevTools for browser checks, DBHub for read-only dev database inspection, and gopls for Go navigation. Leave production code unchanged and use synthetic data, disposable PostgreSQL and the 1C mock by default. |
