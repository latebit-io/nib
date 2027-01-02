# AGENTS.md

For work in `blood/`, on top of the repository's [AGENTS.md](../AGENTS.md).

`blood/` is the nib binary in [Blood](https://blood-lang.org), pinned to 0.0.25 in `package.blood`. [README.md](README.md) says what it does, its limits, and where it differs from the Go binary.

## Checks

- Run `bash blood/pre-commit.sh` after each change: comments, types and ownership, lints, tests with `--asan` and `--tsan`, build.
- Run `make blood-parity` when behaviour changes. `conformance/parity` runs the same cases against the Go and the Blood binary; new behaviour needs a case there.
- `blood check` decides what is valid. It refuses wrong types, broken ownership, unhandled failures and undeclared services.

## Look it up

Blood is young, changes between releases, and is not Rust, Swift or Go. Do not write or judge it from memory of another language.

Before writing Blood, read the skill that ships with the toolchain: `~/.blood/default/share/skill/SKILL.md`. Its `references/traps.md` and `examples/` answer most surprises.

| Question | Command |
|---|---|
| Language, ownership, effects, traps | `blood guide list`, then `blood guide <topic>` |
| Does this function exist, and what does it do | `blood show --docs std.text.join` |
| What a module offers | `blood map --sig 'std.sys.*'` |

## Looks odd, is right

| Blood | Meaning |
|---|---|
| `x: T`, `mut x: T`, `move x: T` | A borrow, an exclusive borrow, a transfer of ownership |
| `-> T needs { S } fails { E }` | The services a function uses and the failures it raises, after the result |
| `f()?`, `f() ?? v`, `try { .. } catch { .. }`, `try f()` | Pass a failure on, replace it, handle it, turn it into a `Result` |
| `fail E { .. }` | Raise a failure |
| `let n: u64 = 0`, then `n += 1` | A local can change; there is no `let mut` |
| `.Some(v)`, `x is .Some(v)`, `let .Some(v) = x else { .. }` | Variants without their enum's name |
| `xs.filter { x => .. }` | A closure as the last argument |
| `service`, `layer`, `provide { .. } { .. }` | An interface, an implementation, and the block that uses it |
| `std.text.join(..)` | Full names; there are no imports |
| `s.byte(i) == '\n'` | A byte compared with a character |

There are no semicolons, no `/* */` comments and no `as` casts.

## Traps

A trap ends the process and skips `defer`. Text from the model, the network or the project must not be able to reach one.

- `s[a..b]` traps when it cuts a character in two. Cut at `s.floor_char_boundary(n)`.
- `v[i]` traps past the end. Integer `+`, `-`, `*` trap on overflow, `/` on zero.
- `to_u64()` and its kind do not trap: a value that does not fit wraps, so limit it first.
- `Map` and `Set` can be slowed down by chosen keys. Use `std.SecureMap` for keys from outside.
- `get`, `find`, `filter` and `keys` copy. Use `get_view` or `for x in v` to borrow.
- A process group can be signalled once: `IoChild.abort`.
- macOS cannot wait for input on `/dev/tty` itself; `terminal.blood` waits on an output of the same terminal.

## Here

- `shell.blood` looks every 50 ms whether a silent command has ended, because the standard library has no wait for "output or exit". It is the only polling loop; add no other.
- The shell guard, the approval question and the hiding of the key must do what the Go binary does. A difference is either removed or listed in `README.md`.
- Text from the model, a command or a server goes through `visible`, `visible_line` or `escaped` before it is printed.
- The list of invisible characters in `visible.blood` is kept by hand. A change to `kit/internal/termsafe` may need one there.
- Plain HTTP is for `127.0.0.1` and `localhost` only.
- Tests of `x.blood` are in `x_tests.blood`.
