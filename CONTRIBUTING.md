# Contributing to Kekkai-AI

Thank you for considering a contribution. This guide covers how to report problems and submit changes.

## Questions and bug reports

Open a GitHub Issue. Japanese and English are both welcome — write in whichever you prefer.

For bug reports, please include:

- What you expected vs. what happened
- The request (phase, `user_input`, `llm_output`) and the response, with **secrets and personal data redacted**
- Your environment (OS, Docker, the policy section involved)

## Feature requests

Requests to add built-in detections (new PII types, new tool-check presets) are especially welcome — new detections default to `log`, so they never change existing behavior. Ideas for structural checks on common tools are also useful.

**Security vulnerabilities must not go through Issues.** Follow [SECURITY.md](.github/SECURITY.md) instead.

## Pull requests

1. Keep the change small and focused; one purpose per PR.
2. Run the tests: `go test ./...` must pass, and new behavior needs tests.
3. Judgment-related changes: describe the effect on accuracy. For prompt or judgment-logic changes, re-run the 182-sentence benchmark (`docs/internal/eval/sem/`) and include the numbers — misses, false positives, and pending counts are tracked per change.
4. Policy format changes that alter the meaning of existing keys require a new policy `version` (existing policies must keep working).
5. Documentation is written in Japanese; keep it consistent with the existing tone.
6. Contributions are licensed under the MIT License, same as the project.

## Branching and workflow

- All changes land on `main` through pull requests — direct pushes to `main` are blocked by branch protection.
- Create a branch from `main` (`git switch -c feat/<topic>`, `fix/<topic>`, or `docs/<topic>`), open a PR, and wait for CI (`Go build / vet / test`, `golangci-lint`, `Admin UI build`) to pass before merging.
- External contributors: fork the repository, create the branch on your fork, and open a PR against `main`.
- Merges are squashed (one commit per PR) and branches are deleted automatically after merge.

## Compatibility rules

- Deterministic checks and their rule IDs are a stable contract: verdicts must stay explainable by rule ID and reason string.
- The semantic addon can only raise severity (ALLOW → review/block); it never relaxes deterministic results.
- The API follows the bundled [OpenAPI schema](docs/openapi.yaml); breaking changes ship with a version bump and release notes.