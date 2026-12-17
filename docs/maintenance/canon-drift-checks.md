# Canon drift checks

Go tests catch a downstream instruction file drifting away from the orchestration canon, `delegationInstructions` in `internal/prompt/system.go`, and keep the parent/child workflow boundary explicit. This doc explains what the checks do, what counts as canon and as a "consumer," and what to do when one fails.

Delegation canon prose lives in `internal/prompt/templates/delegation.md.tmpl`, a `text/template` embedded into the binary via `embed.FS`. `delegationInstructions()` in `internal/prompt/system.go` executes it: prose is edited in the template file, never in Go string constants. Parent and delegated-child methodology lives separately in `workflow_approval.md.tmpl`; children receive its shared editing, verification, and final-response rules plus delegated authorization, but never parent planning or delegation canon.

The specialist roster itself is not hand-written markdown. `internal/prompt/specialists.go` holds it as a typed `[]specialist` slice, and the `## Your sub-agents` table is rendered from that slice — `specialistViews()` projects it into the template data and `delegation.md.tmpl` ranges over it to emit the table rows. Advisor guidance is rendered only by its separately gated template, not by delegation canon. The table therefore cannot diverge from the roster source, and neither check needs to parse markdown to recover it.

## What the checks are

- **Roster vocabulary check** (`internal/prompt/canon_roster_drift_test.go`, `TestConsumersNameOnlyCurrentSpecialists`). Addresses GitHub issue #445 §3: `verify` was renamed to `sanity_check`, `plan` to `evaluate`, and the generic `delegate` tool was removed, but three skills kept instructing the model to call tools that no longer existed. This check takes the current specialist roster from `specialists` and scans consumer files for backticked tokens in a handful of framed patterns (`` `X` sub-agent(s) ``, `` delegated `X` ``, `` `X` delegation ``, `` `X(` `` tool call). Any framed token not in the current roster is a finding. Runs as part of `go test ./internal/prompt/`.

- **Preamble roster match check** (`internal/delegation/preamble_roster_test.go`, `TestPreambleSpecialistRosterMatchesAgentTypes`). Asserts `prompt.SpecialistNames()` is exactly the registered `AgentType` constants, minus an explicit exclusion list (`vision` is internal-only; `follow_up` is not an `AgentType`) — so a Go rename or addition/removal of a sub-agent type that is not reflected in the roster fails immediately. This direction is detected rather than derived: `internal/prompt` cannot import `internal/delegation` to build the roster from `AgentType` directly, because `internal/delegation/bootstrap.go` imports `internal/prompt`. Runs as part of `go test ./internal/delegation/`.

- **Gated-tool reference check** (`internal/prompt/system_test.go`, `TestDelegationCanonDoesNotNameAdvisorWhenDisabled`). Advisor guidance lives only in its separately gated advisor preamble. Delegation canon must not name `advisor` when advisor guidance is disabled, and the test asserts the disabled variant contains no backticked `advisor` in either the normal or override preamble path. Canon would otherwise point the orchestrator at a tool that is not registered in a `delegation.enabled` + `advisor.enabled: false` session. Runs as part of `go test ./internal/prompt/`.

- **Shared skill block check** (`skills/shared_blocks_test.go`, `TestSharedBlocksAreByteIdenticalAcrossSkills`). The `### Worktree Handling` and `### Pre-Commit Checklist` sections are deliberately duplicated verbatim across `skills/{implement,review,simplify}/SKILL.md`. The fix-delegation bullet list is likewise duplicated between `skills/review/SKILL.md` and `skills/simplify/SKILL.md` (only the bullets — the lead-in and trailing sentence deliberately differ in wording). This is workflow machinery, not canon, so it does not belong in the preamble — but it is the same missed-migration risk, so the test asserts each block still occurs exactly once and byte-identically in every skill that carries it. Each block declares its own skill list; editing one copy means editing every copy plus the literal in the test. Runs as part of `go test ./skills/`.

- **Oneshot/skill shared block check** (`internal/oneshot/prompts_shared_test.go`, `TestSharedBlocksMatchSkillCounterparts`). Pins the five spans that `internal/oneshot/prompts/{implement,plan,review}.md` share byte-identically with `skills/{implement,plan,review}/SKILL.md`: the `context_from` inheritance rules in `implement`, the research triggers and `plan.yaml` step schema in `plan`, and the review input list and review status mapping in `review`. The `implement` span starts mid-sentence, because the framing sentence before it diverges between the two documents, and the oneshot prompt continues into step-status rules after it; the check matches it as a substring, so only that run is pinned. Runs as part of `go test ./internal/oneshot/`.

- **Bundled skill budget check** (`internal/prompt/assemble_test.go`, `TestAssembleAllBundledSkillsFit`). Discovers every real embedded skill with `skill.Loader` and `skills.FS`, then enables all discovered names through production `Assemble` with its default policy. Every `ContextSourceSkill` block must fit the shared skill budget without truncation. This check covers the configure skill too, without making it a delegation-canon consumer.

All of them run as part of `make check`.

## Oneshot prompts versus interactive skills

The three `internal/oneshot/prompts/*.md` phase prompts and the interactive skills of the same name were measured paragraph-by-paragraph for identical text. The result:

| Pair | Identical paragraphs | Substantive |
|------|----------------------|-------------|
| `implement` | 2 | 0 paragraphs (both identical paragraphs are bare headings); 1 substantive sentence run |
| `plan` | 3 | 2 |
| `review` | 10 | 4, in two contiguous runs |

The substantive overlap is pinned by the oneshot/skill shared block check above. The `implement` pair shares one substantive run, the `context_from` inheritance rules, inside paragraphs whose framing sentences differ: the skill opens it from a re-brief or consumer task, the oneshot prompt from a task dispatch, and the oneshot prompt continues into step status rules the skill expresses elsewhere. Only that run is pinned. Everything else is deliberately divergent: oneshot runs unattended against a plan manifest and writes phase artifacts, while the skills run interactively with a user in the loop, so the two describe genuinely different procedures even where they share vocabulary. This was measured rather than assumed, and the question is considered settled; do not re-derive a fuzzy or approximate duplication matcher over these files. If a new verbatim block appears, add it to the shared block table; if a pinned block should legitimately diverge, remove it from the table and note the reason here.

## What counts as canon

Only `delegationInstructions` in `internal/prompt/system.go`, and the template it renders, `internal/prompt/templates/delegation.md.tmpl`, are delegation canon. Parent and delegated-child methodology in `workflow_approval.md.tmpl` is shared execution guidance, not delegation canon. A custom system-prompt override keeps the workflow methodology and its working rules around the override text and replaces only the sandbox and execution mode sections; identity, delegation, advisor and LSP guidance, tool batching, output voice, and, for delegated child modes, the delegated task still render. The other preamble templates (`advisor.md.tmpl`, `execution_modes.md.tmpl`, `sandbox.md.tmpl`) and the agent-type prompt templates in `internal/delegation/templates/` are out of scope. The boundary is drawn at `delegationInstructions` because that's where the observed drift in #445 occurred, and because it has the most distinctive vocabulary (specialist names, routing rules, tool names) to check against.

`delegation.md.tmpl` contains two level-guarded sections, `## Your role` and `## Delegation vs direct work`, that are omitted when `sub_agent.orchestration_level: low`; the remaining sections (roster, continuing sub-agents, briefing) render at every level.

The compact configuration reference lives only in `skills/configure/SKILL.md`, which owns the bundled skill's self-contained copy. `skills/configure_test.go` verifies real embedded discovery, exactly one reference heading, the 14,336-byte limit, and coverage of reflected `config.Config` schema paths. The bundled skill budget check above ensures every bundled skill fits the shared assembly budget without truncation.

## Editing canon and consumer files

Canon and consumer-file changes (`internal/prompt/system.go`'s `delegationInstructions`, `internal/prompt/specialists.go`'s `specialists` slice, or any of `skills/{implement,review,simplify,plan,pull-request}/SKILL.md`, `internal/oneshot/prompts/*.md`):

* Update docs/maintenance/canon-drift-checks.md if the change affects what counts as canon or the consumer file list.
* The `## Your sub-agents` table renders from the `specialists` slice in `internal/prompt/specialists.go` — edit the slice, never the markdown.
* Canon must not name a tool gated behind config independently of `delegation.enabled` (e.g. `advisor`); put such mentions in that tool's own preamble section.
* `internal/oneshot/prompts/{implement,plan,review}.md` share five blocks verbatim with `skills/{implement,plan,review}/SKILL.md` (in `implement`, only the `context_from` inheritance sentence run), pinned by `internal/oneshot/prompts_shared_test.go`; edit both copies and the test literal together.
* The `### Worktree Handling` block, the `### Pre-Commit Checklist` block, and the fix-delegation bullet list are each deliberately duplicated verbatim: the first two across `skills/{implement,review,simplify}/SKILL.md`, the fix-delegation list across `skills/{review,simplify}/SKILL.md`. All three are pinned by `skills/shared_blocks_test.go` — edit every copy and the test literal together, never one alone.

## Consumer files

The roster vocabulary check scans:

```
skills/implement/SKILL.md
skills/review/SKILL.md
skills/simplify/SKILL.md
skills/plan/SKILL.md
skills/pull-request/SKILL.md
internal/oneshot/prompts/*.md
```

## This check just failed — now what

A consumer file references a stale tool or sub-agent name (roster vocabulary check), the roster and the registered `AgentType` constants have diverged (preamble roster match check), or canon names a tool that is not always registered (gated-tool reference check). Fix the consumer file, fix the `specialists` slice, or move the gated tool's mention into that tool's own preamble section — there is no waiver mechanism for any of these checks.
