# uBixBellwether

A self-hosted assistant for your documentation site, written in Go.

Visitors ask a question; Bellwether searches your pages, reads the sections that match and
answers from them, with a link to each section it used. It runs on your own GPU, with an
open-weights model served by llama.cpp behind [llama-swap](https://github.com/mostlygeek/llama-swap),
so nothing leaves your network. When your docs have no answer, it records the gap so they can cover it next, and it
can draft a GitHub issue for the visitor to file themselves.

A bellwether is the sheep wearing the bell that the rest of the flock follows. Bellwether
leads people to the right page; the pages do the real work.

> **Status: running in production, being extracted.** Bellwether has answered questions on
> [ubixsys.com](https://www.ubixsys.com) since 2026-12-16 (the bell in the corner of every
> page). Its code lives in the site's repository today and moves here next. The parts that
> are specific to ubixsys.com (its persona, the list of repositories, link rules and eval
> cases) are being turned into configuration first, so that it can serve any site.

## Why Go

uBixSys has a PHP framework, [uBixCore](https://www.ubixsys.com/ubixcore/), so this is a fair
question. Bellwether is a service that sits between visitors and a model and streams, and
that is the kind of service Go does best:

- **Answers stream for a long time.** A grounded answer takes 20 to 70 seconds to stream,
  because the model searches and reads before it writes. In PHP's usual request-per-worker
  model, every open stream holds a whole worker for that long, so a handful of visitors would
  exhaust the pool. Go holds thousands of open streams for the cost of a goroutine each.
- **Its state lives in memory, loaded once.** The search index over every section of the
  site, the per-visitor rate limits and the queue that keeps it to its share of the GPU are
  built at startup and shared by every request. In PHP each request starts empty: the index
  would be rebuilt on every question, or kept in APCu or Redis with something extra to
  coordinate the GPU queue across workers.
- **It ships as one small, sealed image.** A single static binary in a distroless image, with
  no shell, running as non-root on a read-only filesystem.
- **It sits with its siblings.** [uBixVault](https://www.ubixsys.com/ubixvault/) and
  [uBixGate](https://www.ubixsys.com/ubixgate/) are Go too: services in the middle that hold
  connections, proxy and stream. uBixCore is for web applications with business logic and a
  database, where PHP shines, and a uBixCore app can call Bellwether like any other service.

The trade-off, stated plainly: uBixCore would have brought some things for free. It reads its
credentials from uBixVault at boot (Bellwether does the same in about a hundred lines of Go),
and it comes with a machine-enforced coding standard and a shared CI pipeline. PHP can hold
long streams with a long-running runtime such as FrankenPHP, RoadRunner or Swoole, but stock
uBixCore does not run that way today.

## What it does

- **Answers only from your site.** The model gets three tools: search the site, read one
  section, and record a gap. It is told to search before every answer and never to invent
  commands, flags, versions or features.
- **Every link is checked.** A link survives only if it points to a real page of the site (and
  a real section of it) or to a repository you list. A made-up URL reaches the visitor as
  plain text, never as something to click.
- **Records what your docs are missing.** Each gap is stored with the question, restated so it
  makes sense on its own, and what the site should have said. A bug report or feature request
  becomes a prefilled GitHub issue that the visitor files from their own account: Bellwether
  holds no GitHub token.
- **Shares the GPU politely.** It asks llama-swap which model is loaded before every question
  and never makes it load a different one; if another model is loaded, or the machine is
  asleep, it says so and the chat hides. It answers
  at most a set number of questions at once and queues the rest.
- **Keeps little about visitors.** Conversations are tied to a random token kept in the
  visitor's browser. IP addresses are hashed with a salt that changes daily and used only for
  rate limits. Conversations are purged after a set number of idle days; ratings and their
  reasons are kept with them.
- **Gets its credentials from uBixVault.** In Kubernetes it logs in with its ServiceAccount and
  reads its database credentials from uBixVault at startup. No secret in the image or the
  manifests.
- **Publishes your site for machines.** `bellwether export` writes `llms.txt` (every page) and
  `llms-full.txt` (every section, with its link and code blocks) beside your HTML, from the
  same splitter Bellwether answers with, so other assistants read what Bellwether reads.

## How it works

```
visitor ─ question ─▶ Bellwether ─▶ model (OpenAI-compatible, tool calling)
                         │   ▲            │
                         │   └─ tools ◀───┘  search_site · read_section · report_gap
                         │
                         ├─ index: your built site, split at its headings (BM25, in memory)
                         ├─ links checked against the site's real pages and sections
                         ├─ streamed back to the visitor (server-sent events)
                         └─ PostgreSQL: conversations, ratings, gaps
```

Retrieval is in-memory BM25 over the sections of your built HTML, which is enough for a site of
a few hundred pages. The search sits behind one small interface so that
[uBixCollie](https://www.ubixsys.com/ubixcollie/) can replace it for larger collections.

## Measured

Bellwether ships with an eval: questions with what a good answer must and must not do (call
the search, contain a fact, link a section, record a gap, stay in character, refuse an
injection). Each case runs three times and passes on a majority.

On ubixsys.com with Qwen3.8 27B (served by llama.cpp on an RTX 5090 laptop), the current set
of 32 cases passes 32/32.

## Configure

Today Bellwether is configured by environment variables:

| Variable | What it sets | Default |
|---|---|---|
| `LISTEN` | address to listen on | `:8080` |
| `SITE_DIR` | the built site (HTML) to answer from | `/site` |
| `LLM_URL` | llama-swap (OpenAI-compatible, with tool calling) | |
| `LLM_MODEL` | model id; must be the one already loaded | |
| `LLM_REASONING` | `reasoning_effort` passed to the chat template | `low` |
| `MAX_CONCURRENT` | questions answered at once | `2` |
| `DATABASE_URL` | PostgreSQL, for local use | |
| `VAULT_ADDR`, `VAULT_K8S_ROLE`, `VAULT_DB_PATH` | read the database credentials from uBixVault instead | |
| `RETENTION_DAYS` | purge conversations idle longer than this | `90` |

With neither a database URL nor the `VAULT_*` variables, everything is kept in memory.

Per visitor: a burst of 6 questions, then one a minute and 100 a day. Questions are capped at
1,000 characters, and a conversation at 40 messages.

## Not built yet

- A configuration file for the parts that are still specific to ubixsys.com: the persona and
  instructions, the repositories issues may be drafted for, the link rules and the eval cases.
- A container image and Helm chart published from this repository.
- Model servers without llama-swap (plain llama.cpp, vLLM, Ollama): today the "which model is
  loaded" check uses llama-swap's `/running` endpoint.
- Discord: a `/ask` slash command that answers in your server with the same model, sources,
  gap log and limits.
- uBixCollie as the retrieval backend.

## The uBix family

uBixBellwether is one of a family of small, self-hosted tools: [uBixVault](https://www.ubixsys.com/ubixvault/)
holds the secrets, [uBixGate](https://github.com/ubixsys/ubixgate) is the door agents' MCP
calls go through, [uBixCollie](https://github.com/ubixsys/ubixcollie) fetches the passages that
answer a question, and [uBixCore](https://www.ubixsys.com/ubixcore/) is the application
framework. More at [ubixsys.com](https://www.ubixsys.com).

## License

BSD 3-Clause, see [LICENSE](LICENSE). The uBix names and logos are covered by
[TRADEMARKS.md](TRADEMARKS.md).
