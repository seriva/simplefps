# [Feature Name] — Design Plan

**Version:** vX.Y.Z (or `continuous` for unversioned projects)  
**Status:** Draft | In Progress | Completed (YYYY-MM-DD)  
**Related:** [Predecessor or successor plans, superseded plans, foundational PRs, or `None`]  
**Release note:** [One or two plain sentences for `CHANGELOG.md`, written for someone upgrading: what they can do now and why it matters. No task IDs, file paths, or symbol lists. The rest of this plan is for agents and may be as dense as needed.]  

---

## Goal

[One to two paragraphs describing the high-level objective. What problem does this solve? What capability does it introduce?]

**Done means:**
- [Falsifiable completion criterion and what proves it: e.g. all tests pass, zero regressions in `tests/e2e/`]
- [e.g. public API / page / endpoint behaves as specified, covered by `tests/unit/<feature>.test.js`]
- [e.g. invalid input produces a clear error instead of a crash (negative cases in `tests/unit/<feature>-errors.test.js`)]
- [Documentation criterion: e.g. user docs and CHANGELOG.md updated]

---

## Scope Rule & Boundary Matrix

[Define explicit rules for what is allowed in this feature versus what is rejected, and why. This table is the single record of what the plan will not do: every `Excluded` row states its reason so scope creep is stopped before coding. The two *(optional)* rows only apply to projects with multiple targets or runtimes (compilers, cross-platform libraries); delete them otherwise.]

| Category | Rule | Examples / Members | Reason (Excluded rows) |
|---|---|---|---|
| **In scope: core** | Built in this plan; name the root cause (mechanism) fixed, not single repros | [e.g. New settings page, data model change, core algorithm, the one config-merge rule every loader uses] | |
| **In scope: target-specific** *(optional)* | Supported on specific targets only; clear error elsewhere | [e.g. Browser DOM APIs in JS only, SIMD in WASM only] | |
| **Excluded: runtime / platform** *(optional)* | Out of architectural scope; clear error | [e.g. Reflection, raw OS threads, unsupported host calls] | [e.g. Incompatible with the single-threaded runtime invariant] |
| **Excluded: deferred** | Inside architectural boundary, but deferred to a future plan | [e.g. Admin UI, extra export formats, non-critical optimizations] | [e.g. Needs its own design; benchmark-gated follow-up] |

---

## Verified Gaps & Baseline Audit

[Empirically confirmed limitations or bugs found before implementation. Do not guess—run active probes, inspect code/types/output, or write minimal failing tests to prove every finding. Group rows by root cause: for each root, list every path through the same mechanism that was probed (callers, input forms, contexts, targets), failing ones as gaps and passing ones as controls.]

| Area | Finding | Evidence & Probe Reference |
|---|---|---|
| [Component / API] | [Exact behavior observed: e.g. Silent wrong result, missing type, unhandled error] | [Probe: specific command, test fixture, or source citation `src/path/file.js:42`] |
| [Component / API] | [Exact behavior observed] | [Probe: test output or code reference] |

---

## Approach

### 1. Architecture & Design Decisions
[What changes and where (directory/module boundaries), data structures and types, key decisions and why, rejected alternatives and trade-offs.]

### 2. Invariants & Safety Bounds
[Invariants that must hold: e.g. immutable structures stay immutable across function boundaries; zero allocations on hot paths; backward compatibility with existing serialized data.]

### 3. Edge Cases & Error Handling
[Non-obvious scenarios and how each is handled.]

---

## Implementation Tasks

[Flat sequential tasks; check them off (`- [x]`) as they land. Sizing and the task contract are defined in `/bs-plan` Step 4: 1 task = 1 fresh worker + 1 commit + 1 focused local review on `feat/<plan-slug>`, capped at 1–3 exact source files (no globs), ≤ ~150 changed lines / ≤ ~40 edit sites, and 1 concern, with `Files:` / `Spec:` / `Test:` / `Done when:`. Optional `### <Group>` headings are purely cosmetic for readability. Tasks scheduled later from review follow-ups are appended with the next numbers; existing tasks are never renumbered.]

- [ ] Task 1: [Add core data structures / types (no caller migration)]
  - Files: `[1–3 exact source file paths; no globs]`
  - Spec: `[exact exported/method signatures, field names, data shapes, line/function anchors for edits, edge cases, and non-goals]`
  - Test: `[exact test file(s) and concrete input -> expected assertions written first]`
  - Done when: `[runnable command(s) + falsifiable invariant, e.g. unit test passes]`
- [ ] Task 2: [Wire shim / core logic]
  - Files: `[1–3 exact source file paths; no globs]`
  - Spec: `[exact functions/anchors to edit, compatibility shim/dual-write details if refactoring >3 files, edge cases]`
  - Test: `[exact test file(s) and concrete assertions written first]`
  - Done when: `[runnable command(s) + falsifiable condition]`
- [ ] Task 3: [Migrate callers / handle boundaries and update user-facing docs]
  - Files: `[1–3 exact source file paths, docs/; no globs]`
  - Spec: `[exact call sites/anchors to migrate, error behavior, doc updates]`
  - Test: `[exact test file(s) and negative/migration cases written first]`
  - Done when: `[runnable command(s) + grep/invariant check]`
