> **Адаптация к Kudabox (15.12.2026):** этот документ перенесён из проекта korobochka как инженерная политика. Применяется к Kudabox; упоминания другого проекта (ExerciseRun, OpenStack, `docs/references/`, три архитектурных файла) заменены ссылками на актуальные документы Kudabox: `docs/index.md`, `docs/decisions/`, `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, `docs/research/`.

# Agent operating model

## Delivery mode

The project is delivery-first.

Once architecture is settled for the current workstream, the agent may write production code, tests, validation tooling, configuration, infrastructure definitions, systemd units, and documentation.

Do not stop at pseudocode when implementation is requested and no architecture decision is unresolved.

## Active workstream

Every substantial active engineering stage is governed by one owner-designated active workstream under `docs/workstreams/`. The normal location is:

`docs/workstreams/`

An explicit owner-designated path may override that normal location. The exception must be recorded in `AGENTS.md` and `docs/INDEX.md` so startup recovery identifies one unambiguous active workstream.

A workstream is an execution/state document, not an architectural authority. The canonical architecture documents and `AGENTS.md` remain the production authority.

The active workstream must contain at least:

- purpose and scope;
- authoritative inputs (accepted architecture, roadmap, policy);
- prerequisites;
- ordered tasks;
- progress state;
- acceptance criteria;
- blockers and decision boundaries;
- test and evidence expectations;
- recovery/cleanup notes;
- completion and handoff.

Use these task states:

- `TODO`
- `IN PROGRESS`
- `BLOCKED`
- `PASS`
- `FAIL`

Work in dependency order unless evidence gives a concrete reason to change the order.

After a material task, finish verification, update the workstream, and record
material deviations/discoveries, then stop per `Task authorization and stopping`
below; do not automatically continue to the next task.

Do not maintain a speculative detailed plan for the entire platform. Keep a coarse future roadmap if useful, but keep only the current workstream detailed and executable.

When a workstream completes, record its outcome and hand off; the owner activates the next workstream for a later roadmap outcome. There is no checkpoint numbering, no active ExecPlan, and no CP convention unless the owner explicitly reintroduces an ExecPlan for a future bounded operation.

## Task authorization and stopping

Task statuses are exactly `TODO` / `IN PROGRESS` / `BLOCKED` / `PASS` / `FAIL`.

Only explicit owner authorization starts a task. Task status and authorization are separate: completion or terminal status (`PASS`/`FAIL`/`BLOCKED`) of task N never authorizes task N+1. After a material task:

1. finish verification;
2. synchronize required workstream/evidence updates;
3. report and stop.

Without explicit owner authorization, do not implement, design, research, prepare (code or docs), or delegate the next task. Naming the likely next task is allowed.

## Delegation

Delegated scope inherits the narrowest owner/parent/role restriction and may narrow but never broaden it; the parent/orchestrator remains accountable for the result. A worker may perform side effects (external stateful service or database access, host changes, repository mutation, or other side effects) only when both the worker's own delegated scope explicitly allows them and the owner-level authorization permits them. Read-only/reviewer/critic roles cannot mutate merely because the parent has permission.

## Task prompts

Owner task prompts normally include: `AUTHORIZED TASK`, `GOAL`, exceptional `CONTEXT POINTERS`, `CONSTRAINTS`, and `DONE WHEN` / `STOP`. Prompts reference `AGENTS.md` and repository authority rather than restating architecture. Persistent knowledge belongs in the repository, not in prompts. Prompts introduce no framework and no new files.

## Architecture decision boundary

Local implementation details may be decided by the agent.

If unsure whether a decision changes architecture, external contracts, trust boundaries, or durable project semantics, treat it as architectural and ask the owner.

Validation mechanics and thresholds may be selected by the agent when they are local to the experiment, but they must:

- be labeled as project-defined when not source-derived;
- have a written rationale;
- be frozen before the experiment starts;
- not be presented as NIST/OWASP/vendor requirements;
- be escalated if they materially redefine a project requirement or accepted architecture.

## Host-change approval

Read-only inspection is allowed when necessary and safe.

Repository changes within the requested task are allowed.

The following require explicit owner approval before execution:

- package installation/removal;
- system service configuration outside the repository;
- firewall/routing/network changes on the development host;
- creation/modification/deletion of provider, hypervisor, or network resources (for example OpenStack, Kubernetes, OpenVPN, or libvirt objects);
- writes to privileged system paths;
- destructive cleanup;
- changes that can affect unrelated hosts or workloads;
- downloads used as trusted baselines when provenance must be established.

No document alone silently authorizes host changes. An exact host-changing manifest and a separate owner approval are always required before any host-changing operation.

Approval may cover a bounded named manifest rather than every individual command.

Once the owner approves a specific manifest, the agent may execute all predeclared operations inside it, including identity-checked cleanup of resources created by that run, without asking again for each command.

Unexpected operations outside the approved manifest require new approval.

Before destructive cleanup (including `docker compose down -v`/reset demo data), verify the target is the named disposable demo environment and never a pilot/real-data environment; record what is deleted. A fixed name or path alone is never sufficient authorization.

## Failure and retry policy

Do not enter unbounded repair/retry loops.

For an unexpected failure:

1. preserve evidence;
2. identify the likely cause;
3. make one reasoned correction when it does not cross an architecture or approval boundary;
4. re-run the smallest relevant verification;
5. if the same failure class remains after two materially different corrective attempts, mark the task `BLOCKED` and report it unless the workstream explicitly defines a bounded retry procedure.

Do not change acceptance criteria after seeing the experiment result merely to obtain `PASS`.

## Git ownership and commits

The agent is authorized to create local commits without separate approval when all of the following are true:

- the change is one coherent logical unit;
- relevant checks for that unit pass;
- the staged diff has been reviewed;
- unrelated user changes are not included;
- no secret, private key, credential, VM image, or accidental generated artifact is staged.

Do not commit after every edit. Commit at verified logical checkpoints.

Typical commit points:

- an accepted architecture or governance-document update;
- a completed documentation/governance change;
- a validated test/validation-harness change;
- a working implementation slice with its tests;
- a bug fix with a reproducer/regression test;
- completion of a workstream task and its reviewed result.

Before a host-changing experiment, commit the repository state that defines the exact experiment when that state is ready and validated.

Do not knowingly commit a broken intermediate state unless the owner explicitly asks for a checkpoint/snapshot commit.

Keep logically separate changes in separate commits.

Before each commit:

1. inspect `git status`;
2. inspect unstaged and staged diffs;
3. run relevant checks;
4. run `git diff --check`;
5. stage only files/hunks belonging to the logical change;
6. inspect the staged diff again;
7. commit;
8. confirm post-commit status.

If user-owned uncommitted changes cannot be safely separated from agent changes, stop and ask instead of staging them.

Commit messages use a concise form:

`<type>: <imperative summary>`

Useful types include:

- `docs`
- `test`
- `feat`
- `fix`
- `refactor`
- `infra`
- `chore`

Use `docs(architecture): ...` or `docs(workstream): ...` when useful.

Do not push unless the owner explicitly requests it.

Do not amend, rebase, reset, squash, or rewrite existing commits unless the owner explicitly requests it.

Do not create or switch branches unless the owner requests it.

At a completed logical checkpoint, leave no uncommitted agent-owned changes. User-owned changes may remain untouched and must be reported.

## Evidence and commits

Evidence must be reviewed for secrets/sensitive data before staging.

Do not automatically commit large generated binaries, VM images, private keys, temporary known-hosts files, or secrets.

Raw text evidence may be committed when it is reasonably sized, useful for reproducibility, and safe to store. Otherwise commit the evaluation/summary/manifest and preserve the raw evidence at the documented local path until the owner decides its retention policy.

## Definition of Done

A substantial task is complete only when:

- implementation/documentation for the task is complete;
- relevant automated checks have actually run;
- security-sensitive negative tests run where applicable;
- architecture-conformance review passes;
- security review is performed where applicable;
- the active workstream is updated;
- evidence and actual test status are recorded;
- known limitations/blockers are listed;
- project documentation is synchronized;
- no uncommitted agent-owned change remains at the completed checkpoint.

A design claim is not validation evidence.

## Session recovery

`AGENTS.md` defines the sole startup/recovery sequence. This document is not a
second startup sequence: follow `AGENTS.md`. Do not reconstruct authoritative
state from chat memory when repository state is available.

## Study debt

Deep theory does not block delivery unless the owner switches to learning mode.

After a substantial completed slice, update or propose a concise `docs/STUDY_MAP.md` entry with concepts to study, relevant implementation paths, local literature, official docs, and a few self-check questions.
