# AGENTS.md

Instructions for any coding agent working in this repository.

## Six rules of agent-assisted development

They apply to every change built with an agent.

1. **Start with code and project guidelines.** Before building, create the initial code and project guidelines. Draft them from a short questionnaire the developer answers. For nib they are this file.
2. **Repeated corrections become deterministic checks.** When the developer keeps correcting the same thing, turn the correction into a lint, test, hook or pre-commit script, not another prompt line. `make comment-check` is one.
3. **Done means proven.** Done is not "the code is written". Prove the change works with test output, a run transcript or a screenshot. A claim without evidence is not done.
4. **Use it like a person would.** Run the binary, drive the session, call the API, follow the README. Passing unit tests alone is not use.
5. **The builder does not review.** Review comes from a separate agent or a fresh context, given the code, not the builder's conclusions.
6. **One-way operations need confirmation.** Before an irreversible or outward operation (sending email, publishing, deleting, deploying), get the developer's confirmation that it works and may proceed.

## Craft Standards

- **No sycophancy — code or ideas.** Critically review code before presenting: layering violations, missing edge cases, state desync, stale references, channel blocking, rune vs byte vs cell-width confusion, silent error paths, leaky abstractions, wrong architectural layer. Challenge ideas and proposals before agreeing: what's the downside? What breaks? What's the simpler alternative? Is this solving the right problem? Push back when something doesn't hold up — disagreement backed by reasoning is expected.
- **Never silently swallow errors.** Every error must be explicitly handled — logged or surfaced. No `_ = fn()` without a comment saying what is dropped.
- **Comments document, never justify.** A comment says what a symbol, field or step does: inputs, outputs, errors, and the order, locking and concurrency a caller relies on. It never defends a design choice, argues against an alternative, answers a review, cites another project, or explains why the code is right; rationale goes in the PR, the commit message or an ADR. A comment is at most 10 words, counting the whole block; directives (`//go:`, `//nolint`, `// Code generated`) are not counted, and what does not fit goes in `docs/`. Rewrite a justifying or longer comment in any line you change. `make comment-check` (run by pre-commit.sh and CI) fails on a longer one, in Go and Blood files, scripts and configs; caller contracts live in `docs/reference/`. CodeRabbit's two comment checks block a PR that adds one.
- **No timer where an event exists.** Before `time.Sleep`, `time.After`, a timer or ticker, `context.WithTimeout`, a deadline, `WaitDelay`, a polling loop or retry backoff, find the event the code waits for and wait on that: a channel, a context's cancellation, a process exit, a descriptor becoming ready. Use a timer only where time itself is the requirement, and say why in the PR. Never fix a bug or a review finding with a timer; when no event exists, say so. CodeRabbit questions every timer in review.
- **Never hand-roll stdlib functions.** Use `slices.Sort`, `maps.Copy`, `strings.Cut`, etc. — never reimplement standard library functionality to "avoid an import."
- **After each implementation, check for SOLID/hexagonal violations, verify no tui↔engine abstraction leaks, and ensure doc comments on all exported symbols.**
- **If pre-existing issues are found, fix, always leave the code in better state for the next feature**
- **After each implementation run tests and pre-commit.sh.** For a change in `blood/`, follow [blood/AGENTS.md](blood/AGENTS.md) and run `make blood-parity`, which runs `blood/pre-commit.sh` first.
- **A commit message is one line:** a type prefix (`feat:`, `fix:`, `chore:`) and at most five words after it.

## demarkus-soul

All project context — architecture, patterns, build commands, conventions, debugging notes, and roadmap — lives on the demarkus soul.

**Always use the demarkus-memory plugin MCP tools** (`mcp__plugin_demarkus-memory_demarkus-memory__mark_*`) for all soul reads and writes — never the standalone `demarkus-soul` server (its write path is unauthorized; same store, wrong surface).

**important**: never post sensitive information such as api keys, passwords, and anything that can be doc'd 

### Required Preflight (Every Session)

1. `mark_fetch` `/index.md` — get the hub page
2. `mark_fetch` `/patterns.md` — build commands, code style, workflow
3. Fetch other pages as needed: `/architecture.md`, `/debugging.md`, `/roadmap.md`
4. If MCP is unavailable, stop and ask the developer before proceeding

### During Work

- Update soul pages when learning something new
- Use `mark_append` for journal entries and incremental notes
- Always use `expected_version` from a prior fetch when publishing or appending
- After each implementation run tests and pre-commit.sh; for `blood/`, `make blood-parity`

### End of Session

- Add a journal entry to `/journal.md` if something significant happened

### Content Structure

```
/index.md          — Hub page, add project workspace here 
/nib/index.md    - Project specific workspace
/nib/architecture.md   — System design, module boundaries, key decisions
/nib/patterns.md       — Code patterns, build commands, conventions, workflow
/nib/debugging.md      — Lessons from bugs and investigations
/nib/roadmap.md        — What's done, what's next
/nib/journal.md        — Session notes and evolution log
/nib/thoughts.md       — Agent reflections and ideas
/nib/guide.md          — Setup instructions for demarkus-soul
```
### Plans
 - Agents should never store the plans in their own vendor specific folder
 - The agent should always publish the plan to demarkus soul instead
