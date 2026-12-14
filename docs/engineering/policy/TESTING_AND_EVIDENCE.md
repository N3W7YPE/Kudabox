> **Адаптация к Kudabox (15.12.2026):** этот документ перенесён из проекта korobochka как инженерная политика. Применяется к Kudabox; упоминания другого проекта (ExerciseRun, OpenStack, `docs/references/`, три архитектурных файла) заменены ссылками на актуальные документы Kudabox: `docs/index.md`, `docs/decisions/`, `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, `docs/research/`.

# Testing, evidence, and review policy

## Source-first engineering

The project research and engineering corpus under `docs/research/`, `docs/engineering/` and `docs/decisions/` is part of engineering work.

Start with `docs/index.md` and read only sources relevant to the current decision/review.

For substantial engineering claims, keep this chain explicit:

`SOURCE -> PRINCIPLE -> PROJECT DECISION -> IMPLEMENTATION -> VALIDATION`

A source does not become a project decision.

Do not state that NIST, OWASP, a book, or a paper requires a Kudabox-specific choice unless it actually does.

## Requirement traceability

For important project requirements, maintain:

`REQUIREMENT -> IMPLEMENTATION -> TEST -> EVIDENCE`

Security invariants need negative verification where practical.

Examples:

- event LAN cannot reach management;
- direct BLUE DB protocol access is denied by default;
- secrets do not appear in logs;
- reset removes disposable state;
- fixed simulator seed reproduces intended decisions.

## Test-plan integrity

Before running a substantial experiment:

1. verify that each acceptance criterion is actually measured;
2. distinguish source-derived requirements from project-defined thresholds;
3. document the rationale for project-defined thresholds;
4. ensure evaluator logic matches the written criteria;
5. freeze criteria before seeing the result;
6. verify failure paths and exit statuses;
7. define bounded cleanup/recovery;
8. define what evidence is produced.

Do not change criteria after the result merely to convert `FAIL` into `PASS`.

## Testing strategy

Use the smallest set of tests that gives strong evidence for behavior and risk.

Depending on the slice:

- unit tests;
- component tests;
- integration tests;
- protocol/API tests;
- negative authorization tests;
- network isolation tests;
- VM/lifecycle tests;
- reset/recovery tests;
- end-to-end BLUE-flow tests.

Do not use coverage percentage or test count as a substitute for meaningful verification.

Never weaken a security requirement just to make a test pass.

## Evidence discipline

Never invent:

- command output;
- benchmark values;
- passing tests;
- security validation;
- versions;
- screenshots;
- resource usage;
- deployment success.

Separate raw evidence from interpretation when practical.

Raw evidence should preserve:

- command/tool identity where relevant;
- UTC timestamp or run ID;
- exit status where relevant;
- unedited output.

Interpretation/summary should point to raw evidence rather than rewrite it as if it were the original output.

Missing or corrupted mandatory evidence means the corresponding claim is not validated.

## Supply-chain/provenance checks

For external images, binaries, or other trusted baselines, record where relevant:

- official source;
- exact version/build;
- download date/run ID;
- signature/checksum verification path;
- exact checksum;
- file format/metadata;
- verification result.

Do not trust a checksum copied from model memory.

Prefer a signed upstream checksum/manifest or equivalent authenticated provenance chain when the upstream provides one.

## Threat-model update triggers

Revisit the threat model when a change introduces or materially changes:

- a trust boundary;
- a network flow;
- a credential/secret type;
- a privileged component;
- a management interface;
- an externally reachable interface;
- a persistence boundary;
- a runtime/control socket;
- a new third-party component with elevated privileges.

Do not let the threat model become a historical snapshot disconnected from implementation.

## Dependency review

Before adding a material third-party dependency, evaluate:

- why it is needed;
- whether the standard library/existing dependency is sufficient;
- maintenance status;
- versioning;
- security implications;
- transitive footprint;
- license when relevant.

Dependencies that materially change security or operations are architecture decisions and require owner approval.

## Security review

After a substantial security-relevant implementation, review in this order:

1. boundary escape / physical-host compromise;
2. management-plane exposure;
3. cross-container/cross-role access;
4. secrets and credentials;
5. excessive privilege;
6. broken authorization;
7. data integrity/loss;
8. reset/recovery failure;
9. missing/unsafe audit;
10. correctness/reliability.

For each finding record severity, location, consequence, reasoning, correction, and verification.

## Architecture-conformance review

Verify that implementation:

- conforms to the accepted documents: `docs/superpowers/specs/2026-12-14-kudabox-mvp-design.md`, `docs/decisions/ADR-0001..0004`, `docs/domain/domain-model.md`, `docs/architecture/architecture.md`, and `docs/engineering/policy/`;
- does not silently create new architecture;
- preserves host/workload separation;
- preserves trust boundaries;
- matches scenario access rules;
- keeps deferred scope deferred;
- does not turn a validation-only mechanism into undocumented permanent architecture.
