# Korobochka Go engineering design guidelines

Status: `owner-adopted engineering guidance`
Date: `2026-09-13`

> **Адаптация к Kudabox (15.12.2026):** этот документ перенесён из проекта korobochka как инженерная политика. Применяется к Kudabox; упоминания другого проекта (ExerciseRun, OpenStack, `docs/references/`, три архитектурных файла) заменены ссылками на актуальные документы Kudabox: `docs/index.md`, `docs/decisions/`, `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, `docs/research/`.

## Purpose and authority

Korobochka has accepted architecture (`docs/architecture/PLATFORM_ARCHITECTURE.md`,
`DOMAIN_MODEL.md`, `SECURITY_MODEL.md`) and policies (`docs/agent/OPERATING_MODEL.md`,
`STYLE.md`, `TESTING_AND_EVIDENCE.md`). This guide answers one question: how should that
accepted architecture be translated into Go code in routine implementation and review?

- It governs routine implementation and review only, not architecture and not task
  authorization; authorization comes from `AGENTS.md` and the active workstream.
- It is subordinate to all three: `AGENTS.md` owner/governance boundaries, the three
  canonical architecture documents, and owner-designated workstream constraints where
  applicable. Overall conflict resolution follows `AGENTS.md`'s authority order; canonical
  architecture wins over this guide, and this guide changes no task state.
- It complements, and does not duplicate, `OPERATING_MODEL.md` (task flow), `STYLE.md`
  (text mechanics), `TESTING_AND_EVIDENCE.md` (tests, evidence, reviews), and the vendored
  Google Go guidance.
- The detailed provenance and reasoning source is
  `docs/analysis/engineering-design-source-matrix.md` (63 candidate rules, source findings,
  reconciliations); this guide is the adopted, consolidated operating conclusion of that
  matrix, which stays `analysis/provenance, non-authoritative` evidence.
- Architecture change and escalation follow the canonical documents and `AGENTS.md`, not
  this guide (see "Escalation triggers").

### Normative classes

- Architecture invariants (next section) are references and restatements of already-accepted
  authority only; they create no new architecture.
- Defaults prescribe the normal way to write Korobochka Go; deviation needs a concrete reason
  that preserves the architecture, recorded where the review happens.
- Heuristics are judgment: apply them with the current evidence, not mechanically.
- Context-dependent choices belong to the bounded authorized task that owns them; they
  escalate only when the choice crosses an owner boundary.

## Architectural invariants

Restatements of the accepted load-bearing areas, cross-checked in routine review; exact
lifecycle, hierarchy, precondition, and vocabulary semantics stay authoritative in the canonical
documents (`docs/architecture/PLATFORM_ARCHITECTURE.md`, `DOMAIN_MODEL.md`, `SECURITY_MODEL.md`),
which win on any conflict.

- Authority allocation: PostgreSQL authoritative for transactional Korobochka platform state
  (including durable business intent/state where defined by the domain); Neo4j authoritative for
  the mutable authoring graph; ExerciseRelease the authoritative immutable frozen release
  semantics; Temporal owns workflow execution/history only; OpenStack owns actual infrastructure
  effects; Kubernetes holds no business authority.
- Running ExerciseRun independence from mutable Neo4j at runtime; telemetry is never authority.
- Modular-monolith production architecture; no service extraction or new deployment topology
  without an owner architecture decision.
- Accepted identity/immutability semantics: opaque durable identities immutable, unique, never
  reused; scenario-scoped topology identities are validated names; Generations replaced, never
  mutated; immutable ownership/provenance/binding records.
- No cross-system atomicity fiction; uncertainty and mismatch reconcile, never guessed cleanup.
- Provider seam exactly OpenStack production plus fake/test adapter; no generic multi-cloud
  abstraction.
- Fail-closed destructive authorization and reconciliation as the canonical documents define
  them: fresh PRESENT observation, exact immutable binding/identity/scope, durable ownership,
  current operation; UNKNOWN/AMBIGUOUS/ABSENT and any mismatch fail closed where those
  observation and destructive-authorization semantics apply.
- Hostile guests and plane separation: guest root is not platform compromise; cross-run access
  deny by default; management/control planes, credentials, provider APIs, sockets, and
  neighboring runs never reach Sandboxes.

Source matrix trace (all ten invariants): `AUTHORITY-001, AUTHORITY-002, MODULE-001,
DOMAIN-001, TRANSACTION-001, ADAPTER-001, OBSERVABILITY-001, SECURITY-001, SECURITY-002,
ANTI-011`

## Consolidated engineering rules

### Modules and the domain

**1. Dependency direction toward the domain [Default]**
`Source matrix: MODULE-002, ADAPTER-002`
- `internal/domain` imports only the standard library and other leaf/domain packages;
  infrastructure (PostgreSQL, HTTP, Temporal, Neo4j, OpenStack) depends on the domain, never
  the reverse.
- Foreign/vendor types are translated into domain types at the owning package boundary and never
  exported upward; domain and higher layers never import vendor SDKs.
- A domain-owned interface (for example a clock) is the allowed escape hatch, never an
  infrastructure import into the domain.

**2. Cohesive capability packages [Default]**
`Source matrix: MODULE-003, ANTI-009`
- Packages are named for the capability they own (`internal/domain`, `internal/postgres`, future
  workflow, adapter, HTTP packages) and may hold several related types where cohesive.
- Split or merge packages on evidence (dependency cycles, change cohesion), not style; no
  package-per-entity, no one-type-per-file rule, no package-per-layer taxonomy.
- No current file names or package counts are frozen by this guide; the current layout is
  evidence, not permanent structure.

**3. Plain validated Go domain types, accepted vocabulary [Default]**
`Source matrix: DOMAIN-002, DOMAIN-004`
- Express the domain as plain Go types with validated constructors and explicit error returns by
  default.
- Use the accepted vocabulary consistently in identifiers and machine-readable values
  (ExerciseRun, Sandbox, Generation, Resource, Observation: exactly ABSENT/PRESENT/UNKNOWN/
  AMBIGUOUS, Operation, ResourceScope); retired terminology is never reintroduced.
- Introduce tactical DDD ceremony (repository interfaces, domain events, service layers) only
  where a concrete invariant, boundary, or behavior seam requires it.

**4. Aggregates only for genuine atomic invariants [Default]**
`Source matrix: DOMAIN-002, DOMAIN-003`
- Model an aggregate only where a genuine atomic invariant spans several objects and must be
  enforced transactionally (for example ExerciseRun creation: run, sandboxes, generations,
  topology in one transaction).
- Otherwise keep small cohesive value types; do not invent aggregates for convenience or symmetry.
- Add rich behavior to a type only when the behavior genuinely belongs to that value; otherwise
  prefer side-effect-free domain functions with explicit validation.

### Interfaces and abstraction

**5. Real behavioral interfaces, consumer-owned by default [Default]**
`Source matrix: ABSTRACTION-001`
- Define an interface only for a real behavioral seam or dependency, never speculatively and
  never solely for mocking.
- Prefer consumer-owned interfaces placed where the consumer needs them; the provider seam
  interfaces are seam-owned because the provider protocol is the product.
- One real implementation plus an interface is speculative indirection.

**6. Narrow capabilities, concrete types, deep modules [Default]**
`Source matrix: ABSTRACTION-002/003`
- Prefer several narrow single-capability interfaces over one composite god-interface; expose
  concrete types by default and return concrete values from construction.
- Judge each prospective abstraction by depth: it should hide complexity the caller would
  otherwise manage, not forward calls without added value.
- Prefer explicit visibility into real behavior over indirection that protects nothing;
  security-critical paths must stay readable and auditable.

### Persistence

**7. Concrete PostgreSQL Store; no generic persistence [Default]**
`Source matrix: PERSISTENCE-001/002, ANTI-004/005`
- Keep the concrete PostgreSQL `Store` (presently `internal/postgres`) with typed methods and
  static SQL as the current default; this guide does not freeze that exact package name or
  shape. Cohesive PostgreSQL subpackages inside the persistence boundary are allowed.
- Introduce a `Store` interface only when a real narrow consumer contract or behavioral
  substitution need justifies it (consumer-owned, never for mocking alone).
- No `Repository[T]`, no generic CRUD, no `Database`/`StorageBackend` abstraction, no ORM;
  reuse is gained by domain-cohesive methods.

**8. Domain validation on reads; narrow error translation; pgx confined [Default]**
`Source matrix: PERSISTENCE-003, ERROR-002, ADAPTER-002`
- Rows representing domain entities or values are reconstructed through domain constructors and
  validation; malformed domain values are rejected with wrapped errors. Persistence-specific
  records that are not domain objects (operational metadata, audit persistence, internal
  bookkeeping, or future read projections) may use persistence-local representations.
- Persistence exposes stable errors only where a caller actually branches on the
  classification; all other foreign errors remain wrapped, and translation breadth grows only
  when a concrete caller branch appears.
- pgx types are confined to the PostgreSQL persistence package tree and never reach the domain
  or unrelated modules.

### Transactions

**9. One PostgreSQL transaction per atomic business change [Default]**
`Source matrix: TRANSACTION-002/003`
- One PostgreSQL transaction corresponds to one atomic business change; shape Store methods
  around that business boundary.
- Never hold a PostgreSQL transaction open across external network/effect calls; no external
  effect runs inside the transaction.
- Validate in Go before `BEGIN` (fail fast with domain errors). Database-enforced integrity is
  the durable backstop; prefer constraints, CHECKs, foreign keys, uniqueness, and transactional
  semantics where sufficient. Use triggers only when they are the clearest justified enforcement
  mechanism. Go validation and database enforcement complement rather than replace each other.

**10. No cross-system atomicity; durable-first; uncertainty reconciles [Default]**
`Source matrix: TRANSACTION-001/002, WORKFLOW-003`
- Atomicity is claimed only within a single PostgreSQL transaction or statement; PostgreSQL,
  Temporal, and the provider never commit atomically together.
- Durable-first business facts where required: facts that must survive restarts (for example
  Operation and ownership records) are recorded durably before effects, and no in-memory-only
  orchestration state is treated as authoritative across restarts.
- Where the accepted observation and destructive-authorization semantics apply, UNKNOWN/
  AMBIGUOUS/ABSENT outcomes and mismatches fail closed and enter reconciliation; guessed
  cleanup never runs.

### Temporal workflow orchestration

**11. Temporal authority and workflow/activity/domain separation [Default]**
`Source matrix: WORKFLOW-001/003, AUTHORITY-001`
- PostgreSQL owns authoritative Korobochka transactional business state, including durable
  business intent/state where defined by the domain. Temporal owns its workflow execution/history;
  that execution/history is not authority for Korobochka transactional business state. Do not
  say all orchestration state is in PostgreSQL.
- Workflows orchestrate and activities execute external effects through the provider seam and
  other boundaries; business rules remain in domain code and in authoritative PostgreSQL
  constraints/state, never hidden in workflow mechanics.
- Recovery/reconciliation compares and coordinates the two systems according to their
  respective authority; neither duplicates the other's authority.
- Workflows never bypass domain validation or the fail-closed destructive-authorization
  preconditions. Temporal types stay in the workflow/activity package and never enter domain
  code or PostgreSQL.

**12. Exact workflow mechanics are task-local [Context-dependent]**
`Source matrix: WORKFLOW-002`
- The exact workflow/activity decomposition, names, signal/query surface, retry/backoff policies,
  and long-running structure for an operation are chosen within the task that implements that
  operation, with evidence.
- This guide fixes no project-wide Temporal pattern; record conventions in the implementing task.
- If a choice would alter a reserved boundary (authority, trust boundary, cross-component
  protocol, public or durable contract), escalate to the owner.

### Adapters and foreign boundaries

**13. Real adapters only at foreign/effect boundaries [Default]**
`Source matrix: ADAPTER-001/002/003, SECURITY-003`
- Introduce an adapter/translator only when crossing a genuinely foreign model or external effect
  (provider API, persistence, HTTP, graph store); no adapter layers for intra-domain calls or
  future flexibility.
- Vendor types (OpenStack SDK, Temporal, Neo4j driver, HTTP request/response DTOs) are translated
  at the owning package boundary and never exported upward.
- Apply least privilege, no implicit trust, and artifact/evidence provenance discipline at every
  cross-boundary interaction; keep secrets out of logs and code; preserve explicit uncertainty
  rather than guessing it away.

### Errors

**14. Stable errors only for semantic branches [Default]**
`Source matrix: ERROR-001/002/003`
- Define stable exported sentinel/typed errors (used via `errors.Is`/`errors.As`) only where
  callers demonstrably branch on the classification; other failures are wrapped with English
  non-secret context and no leading capitals.
- Translate a foreign error into a domain error only at a semantic boundary where a caller
  branches; no advance error taxonomy.
- Panics are never used for expected conditions; prefer APIs whose parameter space makes failures
  impossible or self-evident (typed validated values, boundary validation, early rejection of
  zero-value misuse).
- Error text and formatting mechanics defer to `STYLE.md` section 3.

### Retries and idempotency

**15. Bounded retries; idempotency scoped to exact effects [Default]**
`Source matrix: RETRY-001/002/003`
- All retries are bounded (explicit count and/or backoff cap). In provider/effectful flows,
  persistent observation ambiguity (UNKNOWN/AMBIGUOUS) or ownership/binding/scope/identity
  mismatch escalates to reconciliation rather than guessing; no guessed cleanup runs.
- Add retry/backoff/dead-letter machinery only with evidence of transient failures a
  bounded retry would resolve; prefer the simplest bounded retry loop at the point of effect.
- Idempotency is claimed only for the exact effects an operation owns, defined by
  observation/reconciliation of those effects; retries never bypass fail-closed destructive
  authorization or the fresh-PRESENT precondition.

### Concurrency

**16. Synchronous by default; concurrency with evidence [Default]**
`Source matrix: CONCURRENCY-001/002/003, TESTING-003`
- Default to synchronous, sequential code; introduce goroutines only where real parallel or
  long-running work exists, with a clear exit condition, error propagation, and ownership.
- Every goroutine has a clear lifetime and exit condition; the creator owns cancellation
  (context) and resources; no leaked or unstoppable background goroutines; bound parallelism and
  backpressure; consider `errgroup` for error-propagating fan-out where it fits.
- Run `go test -race` for components with concurrency.
- Ordinary per-call concurrency is a local implementation decision; a change to the platform's
  major execution model is owner-reserved.

### Construction and wiring

**17. Explicit construction and structural DI [Default]**
`Source matrix: CONSTRUCTION-001/002/003`
- Construct objects explicitly through validating constructors (`NewStore`, `fake.New(cfg)`);
  inject dependencies structurally (constructor parameters), never from global state, service
  locators, or DI frameworks.
- Use simple parameters or options structs by default; consider functional options when a
  constructor's parameter count grows and concrete complexity justifies them.
- For each exported type, decide whether the zero value is usable (documented) or invalid
  (rejected early with a clear error) when that evaluation matters; do not silently leave
  zero-value behavior undefined.

### Tests and seams

**18. Testing seams: real implementations, deterministic fakes [Default]**
`Source matrix: TESTING-001/002/003`
- Prefer tests that exercise real implementations (real domain, real Store, real PostgreSQL where
  authorized) through clear seams; use deterministic in-memory fakes (like the fake/test provider
  adapter) only at real external seams.
- No mock-only interfaces; fakes must be honest (fail closed, concurrency-safe).
- Claim real integration only where tests actually ran against the real service; unavailable
  mandatory evidence is marked `NOT RUN`/`BLOCKED`; include negative/security-failure tests for
  invariants.
- The full testing and evidence policy is `TESTING_AND_EVIDENCE.md`; this rule adds design-level
  seam guidance only.

### Observability and audit

**19. Telemetry, audit, and Ground Truth [Default]**
`Source matrix: OBSERVABILITY-001/002/003, API-003, AUTHORITY-002`
- Logs, metrics, and traces are diagnostic artifacts: they may be sampled, dropped, or
  transformed, and are never authoritative for business state, ownership, or authorization.
  Telemetry never substitutes for a fresh observation or the durable ownership record.
- Field discipline: machine-consumed or externally relied fields are compatibility-sensitive;
  durable audit/business fields follow their own durable contracts; purely diagnostic log/trace
  fields may evolve and are not automatically public/durable contracts. Use stable English
  machine identifiers (`STYLE.md` section 1).
- Durable Operation/audit records and protected Ground Truth live in authoritative PostgreSQL,
  separate from telemetry; instrument where a reader branches on the event and bound
  cardinality/volume.
- Ordinary retention, exporter, library, audit, and access implementation mechanics are
  task-local. Exact choices escalate only when they would change authority, trust/security/
  network boundaries, durable or external contracts, authn/authz, secrets, external evidence/
  logging architecture, or another owner-reserved boundary. OpenVPN mechanics are not
  blanket-local: canonical port/CIDR/PKI/client-packaging choices stay subject to the reserved
  network and trust boundaries in the canonical documents.

### Evolution and fitness checks

**20. Fitness checks protect concepts, not incidental detail [Heuristic]**
`Source matrix: EVOLUTION-001/003, MODULE-002/003`
- Automate low-false-positive import/dependency fitness checks (for example the domain stays
  stdlib-only; pgx confined to the PostgreSQL persistence tree; no SQLite/libvirt usage; vendor
  SDKs only in designated boundary packages) and add them when the relevant subsystem exists.
- Semantic properties (telemetry non-authority, fresh-observation authorization, reconciliation,
  runtime Neo4j independence) remain review and test concerns; static checks cannot prove them.
- Review the fitness-check suite periodically and when a subsystem appears; keep it small and
  retire checks that freeze incidental detail.
- Never freeze current file names, package counts, Store method sets, or the current duplicated
  Go/SQL/helper shape; current implementation is evidence, not permanent structure.

**21. Service extraction is evidence-based and owner-decided [Context-dependent]**
`Source matrix: EVOLUTION-002/003, MODULE-001`
- The platform stays the accepted modular monolith; any service extraction, new cross-component
  protocol, or new deployment topology is an owner architecture decision made only on evidence
  (coupling/cohesion analysis, failure-isolation or scale evidence, staffing constraints).
- Local duplication may beat premature abstraction: extract shared abstractions only after
  repeated genuine uses when the abstraction clearly simplifies (the current Go/SQL
  transition-list duplication is an accidental implementation detail, not evidence for a shared
  generator).

### Anti-overengineering: demonstrated pressure before mechanism

**22. Named mechanisms appear only with demonstrated pressure [Default]**
`Source matrix: ANTI-001..006, ANTI-008/009/012`

These are strong defaults, not universal bans: the named shape is avoided until concrete evidence
requires it, and then it stays minimal.

- Do not create: Manager types that only bundle orchestration without a named responsibility;
  pass-through Service types wrapping a Store or aggregate; Factory packages/structs that merely
  call constructors; unused repository interfaces or generic `Repository[T]`; generic CRUD /
  `Database`/`StorageBackend` / ORM layers; DI frameworks, service locators, or global containers;
  universal ports-and-adapters/hexagonal layering for every package; package-per-entity or
  one-type-per-file rules; premature generics, functional options, or future extension points.
- Each named mechanism may appear when a concrete need exists (a named orchestration unit with
  real behavior, genuinely complex construction, a real narrow consumer-owned seam, real
  duplicated logic a generic removes).

**23. No speculative event/outbox/plugin machinery [Default]**
`Source matrix: ANTI-007/010/011, RETRY-002, TRANSACTION-001`
- Direct function calls are the default for intra-process flow; no internal event/message bus or
  outbox framework is introduced speculatively or for a hypothetical second consumer.
- A concrete durable cross-system publication need (durable publication of a business fact across
  a system boundary) can justify an outbox or equivalent even with one consumer: the requirement
  is durable publication, not consumer count. The event/outbox decision is exactly this
  distinction.
- Speculative plugins, extension registries, and hooks stay out until a concrete extension
  customer exists; the provider seam is the only mandated seam.
- Major cross-component communication architecture changes are owner-gated; generic multi-cloud
  abstraction remains an actual architecture prohibition (exactly OpenStack production plus the
  fake/test seam).

## Escalation triggers

Escalate to the owner, and do not decide locally, when a choice would change:

- authority allocation (which system owns which fact);
- a trust or security boundary (segment or plane separation, where credentials live);
- the provider substrate (any provider kind beyond OpenStack production plus fake/test);
- the major deployment topology (service extraction, new cross-component process/host boundary);
- a new external or cross-component protocol;
- the major concurrency/execution model (event-driven core, worker pools, async task queues);
- an external or durable API/public contract (HTTP/JSON surface, authn/authz, stable contracts);
- the authentication/authorization architecture;
- the secrets-management architecture;
- canonical lifecycle or domain semantics (identity, observation algebra, destructive
  authorization, publication lifecycle, hierarchy).

Ask: does this choice change what the canonical architecture, `AGENTS.md`, or the owner-reserved
deferred list fixes? Source matrix: API-001/002, CONCURRENCY-003, EVOLUTION-002, WORKFLOW-002.
Ordinary local choices do not escalate just because they involve observability, audit, retention,
exporters, or OpenVPN mechanics; only an owner-reserved boundary change escalates.

## Review checklist

Use this in design review of any substantial implementation:

1. Is there demonstrated pressure (a real seam, invariant, or effect) behind each abstraction?
2. Would a concrete function or type suffice instead of the new interface, layer, or option?
3. Does any vendor or SDK type leak into the domain or unrelated modules?
4. Does each PostgreSQL transaction align with exactly one atomic business change, with no
   external effect inside it?
5. Is any external effect falsely presented as rollbackable by a transaction?
6. Are retries bounded and idempotency scoped to the operation's exact effects, with ambiguity
   routed to reconciliation?
7. Does every goroutine have an owner, a lifetime, and cancellation?
8. Is telemetry diagnostic-only, with business/audit facts in authoritative PostgreSQL?
9. Is a hypothetical future pattern being built now (bus, outbox, plugin, generic CRUD,
   `Repository[T]`, extension point)?
10. Does the change cross an owner boundary (authority, trust, provider, deployment topology,
    protocol, execution model, durable contract, authn/authz, secrets, lifecycle semantics)?
