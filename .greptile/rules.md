# Review Tone

Be direct and technical. No pleasantries. Focus on correctness, concurrency safety, and architectural boundaries. Challenge code — disagreement backed by reasoning is expected. Flag silent error paths.

# Cross-Cutting Rules

These apply everywhere in this repository.

- **No silent errors.** Every error must be explicitly handled — logged or surfaced. No `_ = fn()` without a comment explaining why.
- **Doc comments on exported symbols.** Exported Go symbols (funcs, types, consts, vars, methods) need a doc comment beginning with the symbol name.
- **No hand-rolled stdlib.** Don't reimplement `slices.Sort`, `maps.Copy`, `strings.Cut`, etc. to avoid an import.
- **A contract and its test change together.** When a port's doc comment gains or changes a claim, the matching `kit/contracttest` subtest changes in the same pull request.

# Architectural Layering

The repository is multi-module. Import direction matters; depguard enforces it per module and review backs it up:

- `ai/` imports nothing nib-internal. `agent/` imports only `ai/`. `kit/` imports `ai/` + `agent/`.
- `cmd/nib` is built on `kit/` + `ai/` only — never `agent/` directly.
- `cmd/` binaries are the composition root — they wire the layers together.

Flag any import that violates these directions.
