# Review Tone

Be direct and technical. No pleasantries. Focus on correctness, concurrency safety, and architectural boundaries. Challenge code — disagreement backed by reasoning is expected. Flag silent error paths.

# Cross-Cutting Rules

These apply everywhere in this repository.

- **No silent errors.** Every error must be explicitly handled — logged or surfaced. No `_ = fn()` without a comment explaining why.
- **Doc comments on exported symbols.** Exported Go symbols (funcs, types, consts, vars, methods) need a doc comment beginning with the symbol name.
- **No hand-rolled stdlib.** Don't reimplement `slices.Sort`, `maps.Copy`, `strings.Cut`, etc. to avoid an import.

# Architectural Layering

The repository is multi-module. Import direction matters and is enforced by review:

- `ai/` imports nothing nib-internal. `agent/` imports only `ai/`. `kit/` imports `ai/` + `agent/`. `engine/` imports nothing nib-internal (zero nib deps) — never `agent/` or `coding/`.
- `coding/` depends on `ai/`, `agent/`, `engine/`, `kit/` — but **must not** import any UI framework.
- `cmd/nib` is built on `kit/` + `ai/` only — never `coding/` or `engine/`.
- `cmd/` binaries are the composition root — they wire the layers together.

Flag any import that violates these directions.
