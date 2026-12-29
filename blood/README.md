# nib in Blood

An early version of the `nib` binary in [Blood](https://blood-lang.org). The Go modules stay the library; this folder is meant to replace `cmd/nib` once it does what that binary does. Until then `install.sh` and the releases ship the Go one.

Without `-m` it opens a session in the terminal; with it, it answers one message:

```bash
export LLM_BASE_URL=http://127.0.0.1:8080/v1 LLM_MODEL=my-model LLM_API_KEY=any
blood/bin/nib-blood
blood/bin/nib-blood -m "What does this project do?"
```

| Has | Does not have yet |
|---|---|
| One chat-completions provider, streaming | Any other provider, sign-in, `llm.json`, retries |
| HTTPS anywhere; plain HTTP to `127.0.0.1` or `localhost`; IPv4 | Plain HTTP to other machines and `HTTPS_PROXY`, which the Go binary has |
| `bash` with the shell guard, `read_file` | The other tools, pictures |
| A session with `/approve`, `/clear`, `/help`, `/quit` | `/model`, `/login`, `/usage`, `/compact`, `/extension`, `/output-style`, trimming old tool output |
| `-m`, `--output text\|json`, `--root`, `--approve` | `AGENTS.md`, skills, budgets, memory, plugins, MCP, A2A, ACP |

The guard refuses the same commands as the Go one. There is no search or edit tool yet, so its messages send the model to `read_file` or to the developer, where Go's name those tools, and this version is poor at finding things in a large project.

## TLS

HTTPS uses Blood's own TLS library. Its authors call it early pre-alpha, unaudited and not for production, so a key sent through it is less safe than through the Go binary. Use a key you can revoke, with a spending limit.

- It checks the certificate chain, dates, host name and usage against the system's root certificates, and nothing is sent when a check fails. nib has no setting to skip this.
- It speaks TLS 1.3 only, and does not check whether a certificate was revoked.
- `SSL_CERT_FILE` names a PEM file to trust instead of the system's certificates, for a gateway with its own authority. The Go binary reads it too. A file that is missing or holds no certificate is an error when the endpoint uses HTTPS; the Go binary does not say so. The system's certificates are read once, so a change to them needs a new session.
- Redirects are not followed.

## Building

Needs Blood 0.0.25, which `package.blood` pins, and Clang 16 or later.

```bash
bash blood/pre-commit.sh   # every check below, then builds blood/bin/nib-blood
make blood                 # the same
make blood-parity          # the same, then conformance/parity against that binary
```

`pre-commit.sh` here runs, and stops at the first failure:

| Check | Command |
|---|---|
| Comments of at most 10 words | `comment-check.sh` of the repository |
| Types, ownership and granted access | `blood check` |
| Lints and unused code | `blood lint --dead --entry nib.main` |
| Tests, looking for memory errors | `blood test --asan` |
| Tests, looking for data races | `blood test --tsan` |
| The binary builds | `blood build nib.main` |

All run with `--frozen`, so a `package.lock` that does not match `package.blood` fails. Blood 0.0.25 has no formatter, so formatting is not checked.

The repository's own `pre-commit.sh`, `make` and CI cover the Go modules and do not need Blood.

## Sessions

- Ctrl-C stops the run and drops the messages queued behind it. With nothing running it leaves, as Ctrl-D and `/quit` do.
- A message typed while the agent works is sent when the answer is finished, also when the run failed. Any number can wait; the Go session refuses a third.
- `/approve on`, or starting with `--approve`, has every `bash` command approved first. A yes lets that one call past the guard's refusal of file writes and destructive commands; "always" covers the same command until the session ends. `read_file` is not asked about.
- Control characters are removed from the answer and the tool lines, also with `-m`, where the Go binary prints the answer as it came. `--output json` holds it unchanged. The question shows them, and other invisible characters, as escapes such as `\x1b`. The list of invisible characters is fixed and a little shorter than Go's, because Blood has no character categories: an unassigned character is printed as it is.
- A question over 10 lines or 400 characters ends with a line that starts `in short:` and names the command again.
- The whole conversation is sent with each request and nothing is trimmed yet, so a long session ends when the model's context is full. `/clear` starts over.
- With input from `/dev/tty` on macOS, standard output or error must be that terminal too, opened by its own name: macOS cannot tell when `/dev/tty` itself has input. An output on another terminal is not used.
- SIGTERM and SIGHUP end the session with status 0, and the command it was running. A session whose output is a full pipe that nobody reads ends only when the pipe is read or closed; so does the Go one.

## Behaviour

- A host name is looked up in a second `nib-blood` process, started with `--lookup-host`, because Blood cannot interrupt a lookup but can end a process. nib sets no time limit of its own; the system's resolver decides when to give up, and Ctrl-C or a signal ends the wait.
- Words after the flags are refused; the Go binary ignores them.
- Exit status: 0 when the run succeeded or the session ended, 1 when the run failed or the output was lost, 2 for bad usage or settings.
- With `-m`, SIGINT, SIGTERM and SIGHUP end the request or the running command. `--output json` still prints the report, with the text received so far.
- A command runs in its own process group with no standard input. The group is killed on a signal, on a timeout, and when the shell has exited but something it started keeps the output open for a second. Such a background process survives in the Go binary. A child being started at the very moment of the kill can still survive: seen in 1 of 1,500 interrupts on a busy machine, since Blood can signal the group only once.
- Blood's standard library has no single wait for "output or exit", so a silent command is checked for having exited every 50 ms.
- An answer cut off at the output limit is asked to go on, twice in a row at most, and its tool calls are not run.
- A stream that sends nothing for 60 seconds fails the run, as in the Go binary. The first bytes of an answer may take 120 seconds; Go allows 30.
- The API key is replaced by `[key]` in an endpoint's error text. The Go binary shows that text as it came. A key shorter than 8 characters, or one the endpoint encoded in another way, is not replaced.
- An answer that is not an event stream, or has an event that cannot be read, fails the run. The Go binary skips it.
- When an endpoint refuses a request before reading all of it, its reason can be lost: Blood's HTTP library reports the failed write.
- One event of the stream can be 1 MiB (10 MiB in Go) and must be UTF-8. A larger or badly encoded one fails the run.
- Environment values that are not UTF-8 reach commands with the bad bytes replaced, because Blood's `Command` takes text only.
- `read_file` resolves links, checks that the result is inside the project, then opens it. Go checks and opens in one step. A process that swaps a directory for a link between the two could get one outside file read.
