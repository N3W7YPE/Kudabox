# AGENTS.md

## Start here

- For architecture or cross-role work, read [orchestrator.md](orchestrator.md) and the [system architecture](docs/architecture/architecture.md) before planning or delegating.
- Use the [documentation index](docs/index.md) to find the accepted ADRs, domain rules, and the spec or plan for the authorized task. Follow the [operating model](docs/engineering/policy/OPERATING_MODEL.md). Check which review findings and research proposals were accepted before acting on them.
- **Active workstream: none designated.** Before starting or resuming a substantial engineering stage, use the one workstream designated by the owner under `docs/workstreams/`. Record any owner-approved alternate path here and in [docs/index.md](docs/index.md). A spec or plan does not designate a workstream or authorize starting a task; completing a task does not authorize the next one.
- Load applicable skills before acting. The orchestrator owns sequencing, delegation and integrated verification. Specialists work within their assigned scope. Agent communication is in English unless requested otherwise; the product UI is Russian.

## Development tools and data

- [opencode.jsonc](opencode.jsonc) defines the default orchestrator, four specialists and their permissions. The [role and tool table](orchestrator.md#roles-and-tools) explains who uses each tool.
- `gopls`, DBHub and Chrome DevTools are enabled by default. Keep `gopls` on `PATH`. Give DBHub `KUDABOX_DEV_READONLY_DSN` through the process environment, pointing to disposable PostgreSQL with a read-only role. Use Chrome DevTools and Playwright against the local development app.
- Use synthetic Excel workbooks, photos and other fixtures. Keep real operator data, passwords and connection strings out of Git, prompts and external tool calls.
- Use the persistent 1C mock by default for local checks. With explicit authorization and an OData-enabled **test** tenant, use [`@1c-odata/mcp`](https://github.com/hacker-cb/1c-odata/tree/master/packages/mcp) for read-only access to 1C data and metadata. Its local connection and credential management tools also require authorization. The community [1C-Fresh MCP](https://github.com/madebycube/1C-Fresh-MCP) exposes 1C write tools and is not a default. See [official 1C:Fresh OData setup](https://1cfresh.com/articles/data_odata). Neither MCP is a runtime dependency or replaces live acceptance of the application's integration.
- Push or access live services only when explicitly authorized. Follow the repository's verification and evidence rules before handing off changes.
