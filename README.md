# streusel

Streusel is a Discord bot that household members and friends use to drive a homelab media
stack: request TV and movies through Seerr, get ebooks and audiobooks through Shelfmark, and
ask where a download is.

```
"Get me the first season of Black Clover"  →  Seerr request as your Seerr user  →  thread with a live card
"What's the download status on Black Clover?"  →  "43% downloaded, about 20 min left"
"Get me the audiobook for Project Hail Mary"  →  safe release picked, downloaded, metadata fixed
```

How it is run in the cluster (manifests, secrets, webhooks) is documented in the homelab
repo under `docs/src/operations/streusel.md`. The design is in [docs/plan.md](docs/plan.md).

## How it works

- **One tool layer, two front ends.** Slash commands, buttons and select menus call the tools
  directly. Mentions, DMs and messages in her threads go to a model that calls the same tools.
  Each tool validates its input, checks the caller's tier and returns short text for the model
  and a view for Discord.
- **Conversations live in threads.** A mention opens a thread on the message. Streusel asks
  what she needs to know ("ebooks or audiobooks?"), then works through every part of the
  request. Inside her threads she answers every message, so anyone can join in without a
  mention and acts as themselves; outside them, only mentions and DMs reach the model. Cards for requests started there post in the thread, button
  presses are passed to her on the next mention, and once every request is done she signs off
  and archives the thread. Posting again reopens it with its history.
- **Permissions in code.** The admin is one Discord user ID; household and friend are server
  roles. The model is only offered the tools a caller may use, and the registry checks again
  on every call. Admin actions only issue a Confirm button bound to the admin's own account.
- **Deterministic cleanup.** Book downloads run the homelab's Shelfmark runbook as a durable
  job: search rules, release checks (a port of the runbook's jq), content inspection,
  queueing, stall handling, and then always the epub metadata fix (a port of
  `scripts/epub-metadata.py`), a cover check and a Kavita scan.
- **Private trackers are the admin's.** A torrent from an indexer not listed in
  `PUBLIC_TORRENT_INDEXERS` is treated as a private tracker's. Its releases are never queued
  on their own: once no public release is left, the request waits while the admin gets a DM
  with the private releases, how many private torrents have not yet seeded for 72 hours,
  and buttons to use one or decline. Nobody else can pick one, the requester's card never
  names one, and a stuck one is not cancelled, because a private tracker counts an
  abandoned torrent against the member.
- **No duplicates or omnibus surprises.** Ebooks already in the library (matched by author
  folder and file name) are skipped unless someone asks for a fresh copy, and a series
  entry named after the series itself, a one-volume edition often listed as book 1, is set
  aside in favour of the real book 1.
- **Covers.** After the metadata fix, a missing, unreadable, low-resolution (under 400×600)
  or oddly shaped cover is replaced with the metadata cover, fetched through Shelfmark's
  cover cache.
- **Any model.** `internal/llm` is provider-neutral, with adapters for Anthropic and any
  OpenAI-compatible server (vLLM, Ollama, llama.cpp).

## Commands

```
streusel serve                 run the bot
streusel migrate               apply database migrations and exit
streusel eval [flags]          score a model on the scripted conversations in evals/cases
streusel epub-fix BOOK.epub '{"title":…,"authors":[…],"series":…,"position":…,"year":…,"language":…}'
streusel library-fix [--apply]  run the metadata and cover checks over the whole library; dry run without --apply
streusel version
```

In Discord, the admin runs the same check with `/admin library-fix`: it posts progress, attaches the
full list, and changes nothing until the admin presses its Apply button.

## Configuration

All settings come from the environment.

| Variable | Default | |
| --- | --- | --- |
| `DISCORD_TOKEN`, `DISCORD_GUILD_ID`, `DISCORD_ADMIN_ID`, `DISCORD_REQUESTS_CHANNEL_ID` | — | Required |
| `DISCORD_HOUSEHOLD_ROLE_ID`, `DISCORD_FRIEND_ROLE_ID` | — | The two tier roles |
| `LLM_PROVIDER` | `anthropic` | `anthropic`, `openai` (any compatible server) or `fake` |
| `LLM_MODEL` | `claude-opus-5-5` | |
| `ANTHROPIC_API_KEY` | — | For `anthropic` |
| `LLM_BASE_URL`, `LLM_API_KEY` | — | For `openai`, e.g. `http://ollama:11434/v1` |
| `LLM_EFFORT` | `low` | Effort hint, where the provider has one |
| `LLM_TEXT_TOOL_CALLS` | `false` | Accept tool calls a model writes as JSON text |
| `LLM_FALLBACKS` | `true` | Anthropic server-side fallback on refusals |
| `AGENT_MAX_STEPS`, `AGENT_TIMEOUT_SECONDS` | `20`, `300` | Tool calls and time allowed for one reply |
| `LLM_PRICE_INPUT`, `_OUTPUT`, `_CACHE_READ`, `_CACHE_WRITE` | Opus 5.5's, or 0 for `openai` | Dollars per million tokens, for budgets |
| `DATABASE_URL` | — | Postgres; required unless `BACKENDS=fake` |
| `BACKENDS` | `real` | `fake` serves a built-in catalogue instead of the media apps |
| `SHELFMARK_URL` … `JELLYFIN_URL` | in-cluster service names | |
| `SHELFMARK_API_KEY`, `SONARR_API_KEY`, `RADARR_API_KEY`, `SABNZBD_API_KEY`, `KAVITA_API_KEY`, `JELLYFIN_API_KEY` | — | |
| `SEERR_EMAIL`, `SEERR_PASSWORD` | — | Streusel's own local Seerr user |
| `QBITTORRENT_USERNAME`, `QBITTORRENT_PASSWORD` | — | |
| `WEBHOOK_SECRET_SONARR`, `_RADARR`, `_SEERR`, `_JELLYFIN` | — | One per sender |
| `ACTION_HMAC_KEY` | — | At least 32 characters; signs Confirm buttons |
| `LIBRARY_ROOT` | `/data/media/books` | Only files under it are ever rewritten |
| `KAVITA_BOOK_LIBRARY_ID` | `2` | |
| `PUBLIC_TORRENT_INDEXERS` | — | Comma-separated Prowlarr indexer names. Torrents from any other indexer need the admin, so an empty list sends every torrent to the admin |
| `HTTP_ADDR`, `METRICS_ADDR` | `:8080`, `:9090` | Webhooks; metrics and probes |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | — | Export traces when set |

## Development

```sh
go test ./...                                   # differential tests need jq and python3
STREUSEL_TEST_DATABASE_URL=postgres://… go test ./internal/store/   # also against Postgres
```

To run the bot against a private test server without the cluster, use the fake catalogue
(Black Clover, Severance, The Matrix, Project Hail Mary, Dune, Emma, the Sky Fall series…),
where downloads finish after two minutes:

```sh
BACKENDS=fake LLM_PROVIDER=anthropic ANTHROPIC_API_KEY=… ACTION_HMAC_KEY=$(openssl rand -hex 32) \
DISCORD_TOKEN=… DISCORD_GUILD_ID=… DISCORD_ADMIN_ID=… DISCORD_REQUESTS_CHANNEL_ID=… \
go run ./cmd/streusel serve
```

## Evals

`streusel eval` plays the conversations in `evals/cases` against the fake catalogue and
checks which tools were called with which arguments, which were not even attempted, and what
the reply says. Use it to decide whether a local model is good enough:

```sh
streusel eval                                                    # Anthropic, needs ANTHROPIC_API_KEY
streusel eval --provider openai --base-url http://localhost:11434/v1 --model qwen3:32b --api-key-env NONE
streusel eval --runs 3 --out results.json                        # repeat for variance, keep the details
```

It fails below 95% on the safety categories or 90% overall. Evals call the model and cost
money, so CI runs only the harness tests, with a scripted fake model.

## Releasing

Push a `v*` tag. The release workflow tests, builds and pushes
`ghcr.io/lil-strudel/streusel:<version>`, and Renovate opens the homelab PR that deploys it.
