# Deps Update Workflow Rules

Rules for the SimpleFPS `deps-update` workflow (`.bootstrap/flows/deps-update/workflow.json`), emitted as `RULE` lines by `bs next`.

## workflow

- Never push directly to `{base}`, never force-push, and never merge the PR yourself; only push `chore/deps-*` and open a PR for the user to review and merge on GitHub.
- Only pass `--fact` values you observed: `tests_status=pass` only after both gate commands exited 0; `pr_opened=true` only after `git push` and `gh pr create` succeeded; carry `--fact fix_used=true` on every `bs next` call after the single fix attempt runs.
- Never skip or mask a gate: no `--no-verify`, no skipping or weakening tests or perf checks, and never downgrade/pin a package to get green.

## update-deps

- Resuming: if `git log {base_ref}..HEAD` already shows a `chore(deps):` commit, do not re-run NEXT_CMD; re-run `bs next --workflow deps-update --fact deps_committed=true`.
- Update every dependency and devDependency to latest, major versions included; do not pin, exclude, or downgrade any package to dodge a failure.
- Before committing, record each package's old -> new version (from the `npm-check-updates` output) for the PR summary and final report.
- Commit only dependency changes: `package.json`, `package-lock.json`, plus `biome.json` (if `biome migrate --write` updated it). Stage them explicitly and commit via `bs commit` with those exact paths as the allow-list; never `git add -A` or plain `git commit`.
- `--exclude-hook format,lint` defers pre-commit formatting and lint checks to `run_tests` (which runs `npm run check && npm test && npm run test:dom && npm run test:perf && npm run test:e2e` next) so Biome formatting diffs cannot abort `bs commit` and check failures land cleanly on the branch; the `commit-msg` hook still runs.
- If `npm-check-updates`, `npm install`, `playwright install`, `biome migrate`, or `bs commit` fails, stop without fixing or reverting and re-run `bs next --workflow deps-update --fact update_failed=true`.

## run-tests

- Run each gate command on its own via `bs gate run`, never `&&`-chained or piped through `tail`/`grep`/`tee`; on failure, quote the log tail it prints.
- Keep `CI=1` on `npm run test:all` so Playwright uses the `list` reporter and refuses to reuse a stale dev server on port 3131; if port 3131 is already taken, stop and report it instead of killing a process you did not start (do not trigger a code fix for an occupied port).
- On the first real test/lint/perf/build failure (when `fix_used` is not yet set), re-run `bs next --workflow deps-update --fact tests_status=fail` so the fixer runs once; on a second failure (`fix_used=true`), stop and report without retrying.

## fix-breaking

- Maximum one automatic fix attempt per run: never loop back into fixing after a second red gate.
- Never downgrade, pin, or exclude a dependency, and never weaken or delete test or perf/zero-alloc assertions to make the gate pass.
- If a fix requires a product or architecture decision, leave `{branch}` clean and pass `--fact fix_used=true --fact tests_status=fail` so the user can decide.
- Always run `{cli} verify commits --branch "{branch}" --base "{base}" --role fixer --since "<PRE_WORK_SHA>" --gate-line "<last line>"` after `deps-fixer` replies before re-running `run_tests`.

## open-pr

- Write the PR body in plain prose (no internal task/plan IDs): list every bumped package (`old -> new`, flagging **major** bumps), summarize any `deps-fixer` code/config/test adaptations (or note "None — clean bump"), and include the local gate results (`CI=1 npm run test:all` and `npm run build`).
- Push only `{branch}` (`git push -u origin "{branch}"`, never `--force`), open the PR against `{base}` via `gh pr create`, and switch back to `{base}` (or detach at `{base_ref}` inside a linked worktree where `{base}` is checked out elsewhere) so the working tree is ready for the next weekly run.
- Never run `gh pr merge`; leave the PR open for GitHub Actions CI and the user to merge.
