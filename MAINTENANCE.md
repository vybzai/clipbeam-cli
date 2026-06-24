# Maintenance — keep every endpoint in sync

clipbeam's surface (verbs, flags, exit codes, install methods, transports) is
described in **many places across two public repos**. Some are generated from a
single source of truth; most are hand-maintained mirrors. When you change the
surface and forget a mirror, the docs, the website, and the agent-facing
onboarding drift out of agreement — which is exactly the kind of rot that bites.

**The rule: after any surface change, walk the relevant propagation rule below
and update every listed endpoint in the same PR. No partial updates.**

Repos:
- **CLI** — `vybzai/clipbeam-cli` (this repo)
- **Site** — `vybzai/clipbeam-site` (the deployed landing page → Vercel project
  `clipbeam-site`, `https://clipbeam-site.vercel.app`)

---

## Sources of truth (generated → never hand-edit downstream)

| Source of truth | Lives in | Propagates to | How |
|---|---|---|---|
| **Command surface** (verbs, flags, `--json` shapes, exit codes, channel/cid rules) | `cmd/clipbeam/cli/schema.go` (`commandTable()`, `exitCodeTable()`, `buildSchema()`) | the embedded agent skill | edit `schema.go`, then **regenerate**: `go test ./cmd/clipbeam/cli/ -run TestSkillDoesNotDrift -update` |
| **Embedded agent skill** (`SKILL.md` + `AGENTS.md` that `clipbeam install-skill` drops into `~/.claude/skills` and `~/.codex/skills`) | `cmd/clipbeam/cli/skillfs/SKILL.md`, `skillfs/AGENTS.md` | shipped inside the binary | **GENERATED** by `generateSkillMarkdown`/`generateAgentsMarkdown`. **Never hand-edit.** CI gate `TestSkillDoesNotDrift` fails the build on drift. |
| **Exit codes** (numeric) | `cmd/clipbeam/cli/exit.go` (`ExitOK..ExitRemoteIO`) | `schema.go` `exitCodeTable()`, then docs | keep `exit.go` and `exitCodeTable()` in lockstep, then regenerate the skill |
| **Schema/wire tags** (`clipbeam.v1`, `envelope-v1`) | `cmd/clipbeam/cli/output.go` (`schemaVersion`, `wireProtocol`) | asserted by `jsonshapes_test.go` | **frozen** — changing either is a wire-contract break |
| **Release version** (semver) | the **git tag** (injected via `.goreleaser.yaml` ldflags `-X main.version`) | `version`/`schema`/`/health` report it automatically | do **not** hardcode a version in Go source; the only manual version edit is `CHANGELOG.md` |
| **Envelope v1 wire** (HTTP routes, headers, `recv` body, CB01 frame) | `PROTOCOL.md` + `internal/wire` + `internal/sshx/cb01.go` (fixtures in `testdata/interop/`) | — | **frozen**; guarded by `interop_test.go` / `fuzz_test.go` |

Everything below is a **manual mirror** with no drift guard — these are the ones
that silently go stale.

---

## Propagation rules (when you change X, you MUST also update …)

1. **A command / verb / flag / `--json` shape / per-command exit code**
   → edit `schema.go` → run `go test ./cmd/clipbeam/cli/ -run TestSkillDoesNotDrift -update`
   (regenerates `skillfs/SKILL.md` + `skillfs/AGENTS.md`) → then manually update:
   `README.md` command table · root `AGENTS.md` (repo guide — distinct from the
   generated `skillfs/AGENTS.md`) · `clipbeam-site/llms.txt` Commands list ·
   `clipbeam-site/index.html` feature copy **and** the `<template id="llm-prompt">`
   block · `site/index.html` (the CLI repo's own landing page — see note). Never
   hand-edit `skillfs/*`.

2. **An exit code** → edit `exit.go` **and** `schema.go` `exitCodeTable()` in
   lockstep → regenerate the skill (`-update`) → update the spelled-out exit-code
   list in `clipbeam-site/llms.txt` and any `README.md`/`SECURITY.md` mention.

3. **The install method** (brew tap, `install.sh` URL, `go install` path) →
   update `install.sh` and/or `.goreleaser.yaml` → then every hardcoded copy:
   `README.md` Install · `clipbeam-site/llms.txt` Install · `clipbeam-site/index.html`
   (`#i-brew`, `#i-brew-2`, `#i-curl`) **and** its `<template id="llm-prompt">` ·
   `site/index.html`. Keep `.goreleaser` `name_template` byte-compatible with
   `install.sh`'s asset-name derivation.

4. **Transports / tiers** (SSH/Tailscale, listen modes, token storage) →
   `PROTOCOL.md` and/or `SECURITY.md` and `docs/SERVICE.md` → then sync the
   transport prose in `README.md`, `clipbeam-site/llms.txt` (Security/Protocol),
   `clipbeam-site/index.html`, and `site/index.html`. A **true** wire change also
   touches `internal/wire` + `testdata/interop` and bumps `wireProtocol` — but
   Envelope v1 is frozen, so this should be rare and deliberate.

5. **`install-skill` itself** (targets, flags, default dirs) → `installskill.go`
   → `README.md` install-skill row · `clipbeam-site/llms.txt` Commands +
   "Make your agent skill-aware" section · the install-skill step in **both**
   copy-for-LLM blocks (`clipbeam-site/index.html` `<template id="llm-prompt">`
   and `site/index.html` if present).

6. **A release / version bump** → tag only (ldflags inject `main.version`); the
   only manual edit is `CHANGELOG.md`. The embedded skill deliberately omits the
   version, so a bump does **not** force a skill regen.

7. **Tagline / positioning / OG branding** → `clipbeam-site/index.html`
   `meta`+`og:`+`twitter:` tags → regenerate `og.png` from `og.svg` →
   `clipbeam-site/llms.txt` summary line → `README.md` lede → `site/index.html`
   title/description.

---

## Pre-release checklist

- [ ] `go test ./...` green (includes `TestSkillDoesNotDrift` — proves the
      embedded skill matches `clipbeam schema`)
- [ ] `golangci-lint run`, `goreleaser check`, `shellcheck --shell=sh install.sh`
- [ ] Walked every propagation rule touched by this change; all mirrors updated
- [ ] `README.md`, `clipbeam-site/llms.txt`, and both `index.html` copy-for-LLM
      blocks agree on the verb list and install methods
- [ ] `CHANGELOG.md` updated; tag pushed
- [ ] Site redeployed: `cd ../clipbeam-site && vercel --prod --yes` (and
      `git push` both repos)

---

## Notes

- **`site/index.html` is a second landing page that lives inside THIS repo**,
  separate from the deployed `clipbeam-site` repo. It silently duplicates verbs,
  install commands, and meta. It is an easy-to-forget sync target — keep it in
  step, or retire it if it is no longer wanted (it is not the deployed site).
- The polished **macOS app is a separate (private) tier** with its own parallel
  agent skill; keep public positioning consistent with "the CLI is open source;
  the macOS app is a separate tier" but do not mirror app internals here.
