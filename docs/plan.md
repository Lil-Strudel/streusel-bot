# Streusel: implementation plan

## Context

Household members and friends want to drive the media stack from Discord: request TV and
movies, get ebooks and audiobooks, and ask "where is my download?". Today books go through
`docs/src/operations/shelfmark-agent.md`, a runbook for an AI agent to follow with curl, jq and
`kubectl exec`. That needs a VPN, a kubeconfig and the admin Shelfmark key. Streusel replaces
it with a Go bot in the cluster. Each tool runs in code and makes its own checks. The model only
reads requests and explains results. Permissions are enforced in code, and cleanup such as the
epub metadata fix runs every time.

Settled decisions (from the brief and the interview):

- Name `streusel` (the repo is `streusel-bot`), Go, Discord only, agent loop hosted by us, works with any LLM provider (Anthropic `claude-opus-5-5` first, an OpenAI-compatible local model later).
- One tool layer with two front ends. Tiers are enforced in code.
- **Friends:** TV/movie requests go through Seerr *as the friend's own Seerr user*, so Seerr's per-user auto-approve decides. Book and audiobook downloads are direct for friends, limited by a daily cap.
- **Tiers:** Household and Friend come from Discord server roles. Admin is one Discord user ID pinned in config. No Discord role can grant admin.
- **Tracing:** OpenTelemetry in the code with no backend in v1. Every log line carries `trace_id`, and each turn and tool call is recorded in Postgres. Adding Tempo later only needs an env var.
- **Retention:** full chat transcripts are kept for 30 days, then only usage counters. `/forget` deletes your own history.
- **Credentials:** Streusel gets its own credential for every app it calls, so its access can be rotated or revoked without touching anything else (see §9).
- **Channels:** `#requests`, and `#admin` later; conversations happen in threads opened by mentions (see "Agentic threads" at the end). The budgets in §10 are accepted.
- **Local model:** not chosen yet, so nothing is built around one model. The endpoint is just `LLM_BASE_URL` + `LLM_MODEL`.
- **qBittorrent:** the bot uses a qBittorrent login for stall detail.
- **Audiobooks:** Audiobookshelf handles its own scanning. No post-download logic in v1.
- **The streusel-bot repo is public.**

---

## 1. Repository and delivery

**A separate repo, `github.com/Lil-Strudel/streusel-bot`**, copying `../ambient2mqtt`. It lives in
the existing local directory `streusel-bot/`, which needs a `git init`. The Go module path matches
the repo (`github.com/Lil-Strudel/streusel-bot`), so `go get`, pkg.go.dev and Renovate all resolve
it. Everything else is still named `streusel`: the binary (`cmd/streusel`), the image
(`ghcr.io/lil-strudel/streusel`), the Kubernetes resources and the Discord app. The homelab repo
holds only manifests and docs, as it does for ambient2mqtt
(`kubernetes/apps/home-automation/ambient2mqtt/`).

- `Dockerfile`: the same as ambient2mqtt's (`golang:1.27-alpine` build, `CGO_ENABLED=0`, `distroless/static-debian12:nonroot`, OCI source label).
- `.github/workflows/ci.yml` (push/PR): `gofmt -l`, `go vet`, `go test -race ./...`.
- `.github/workflows/release.yml`: copied from ambient2mqtt. On a `v*` tag it runs vet and test, then pushes `ghcr.io/lil-strudel/streusel:<semver>` for linux/amd64.
- `renovate.json` in the streusel-bot repo. ambient2mqtt has none. Use `config:recommended` with the gomod (`postUpdateOptions: ["gomodTidy"]`), github-actions and dockerfile managers, plus `lockFileMaintenance`.
- **Homelab side:** `kubernetes/apps/media/streusel/`, listed in `kubernetes/apps/media/kustomization.yaml`, under the existing `media` Flux Kustomization (`clusters/main/media.yaml`, `dependsOn: platform-configs`, so the CNPG and VM CRDs already exist). The image tag in `deployment.yaml` is already covered by Renovate's `kubernetes` manager (`/kubernetes/apps/.+\.ya?ml$/`). Add one `packageRules` entry for `ghcr.io/lil-strudel/streusel` with `schedule: ["at any time"]`. Then a release opens a homelab PR within minutes instead of waiting for Monday. Merging it is the deploy. App images are tracked in their manifests, not in `versions.md` (see media.md), so the versions table gets no row.
- Docs: `docs/src/operations/streusel.md` (what it does, secrets, webhook wiring, troubleshooting) goes in `SUMMARY.md`. Also add to `media.md`'s app, secrets and pod-mount tables, and add a note at the top of `shelfmark-agent.md` that Streusel automates it. All of this follows `docs/src/decisions/commenting.md`: the explanations go in docs, and manifests get almost no comments.

## 2. Architecture

```
cmd/streusel/            serve | eval | epub-fix (manual CLI for the Go port) | migrate
internal/
  config/                env → typed config, validated at start
  discord/               adapter: gateway, command registration, interaction routing, card rendering
  agent/                 the loop: prompt assembly, provider calls, tool-call validation, step/budget limits
  llm/                   Provider interface + types;  llm/anthropic, llm/openaicompat, llm/fake
  tools/                 Registry + one file per tool; the only entry point to actions
  authz/                 Caller resolution, tier policy table, confirmation tokens
  books/                 Shelfmark workflow: match, releasecheck (jq port), inspect check, job steps
  epub/                  Go port of scripts/epub-metadata.py
  media/                 status tracer: Seerr → Sonarr/Radarr → queue → qBittorrent/SABnzbd
  clients/<app>/         typed HTTP clients with endpoint allowlists: shelfmark, seerr, sonarr, radarr,
                         qbittorrent, sabnzbd, kavita, jellyfin
  events/                webhook server (/hooks/*) + progress poller → "reconcile request X" jobs
  jobs/                  durable job runner on Postgres (FOR UPDATE SKIP LOCKED)
  tracker/               request lifecycle: request↔thread, card state, pings
  budget/                rate limits and per-user daily budgets
  store/                 pgx/v5, sqlc queries, goose migrations embedded
  telemetry/             slog JSON, OTel, Prometheus registry
```

**Boundaries.** Imports only point down: `discord → tools/agent/tracker`, `agent → llm, tools`,
`tools → authz, books, media, budget`, `books/media → clients, epub, store`. Nothing below `tools`
imports `discord` or `llm`. Domain code returns typed results. `discord` turns them into cards, and
`tools` turns them into short text for the model. Webhooks never change state directly. They only
queue a reconcile job, which reads the truth back from the apps, so there is one code path.

**Discord library: `disgoorg/disgo`.** The bot is mostly interactions: autocomplete, buttons, selects
and poster cards. disgo has typed builders for these, including Components V2 (containers,
sections with thumbnails, media galleries), plus typed snowflakes, REST calls that take a
`context.Context`, and built-in rate-limit handling. discordgo is the most widely used, but it is
loosely typed and has been slow to add new component types. arikawa is well typed, but its
interaction support is behind disgo's. The Phase 0 spike confirms Components V2, threads and
autocomplete. If disgo fails it, fall back to discordgo. The bot connects out over the gateway
websocket, not an HTTP interactions endpoint, so it needs **no inbound internet path**. Intents:
`Guilds`, `GuildMessages`, `DirectMessages`, and `MessageContent` (privileged): replies in her
chat threads don't mention her, and a mention of her managed role carries no content without it. Member roles are fetched over REST and cached
for 5 minutes, so the privileged `GuildMembers` intent isn't needed.

## 3. LLM provider abstraction

```go
type Provider interface {
    Name() string
    Complete(ctx context.Context, req Request) (Response, error)
}
type Request  struct { System string; Messages []Message; Tools []ToolDef; MaxTokens int; Hints Hints }
type Message  struct { Role Role; Parts []Part; Opaque map[string]json.RawMessage } // opaque keyed "provider:model"
type Part     struct { Text string; Call *ToolCall; Result *ToolResult }              // exactly one set
type ToolCall struct { ID, Name string; Args json.RawMessage }
type ToolResult struct { CallID, Content string; IsError bool }
type ToolDef  struct { Name, Description string; Schema json.RawMessage }
type Response struct { Message Message; Stop StopReason; Usage Usage } // Stop: End|ToolCalls|MaxTokens|Refused|Other
type Hints    struct { CacheStablePrefix bool; Effort string }          // providers may ignore
```

Streaming is not in v1. Discord limits message edits, answers are short, and a typing indicator
covers the wait. An optional `Streamer` interface can come later.

**Anthropic** (`anthropic-sdk-go`):
- Tools are `strict: true` with `additionalProperties: false`. `tool_choice` is `auto`, because forced `any`/`tool` returns a 400 on Opus 5.5.
- Thinking is always on with Opus 5.5, so `thinking` is omitted. `output_config.effort` comes from `Hints.Effort`. The default is set explicitly (Opus 5.5 defaults to `medium`), and the eval suite tunes it per route, probably `low` for chat.
- `cache_control` goes after tools and system. Tools are kept in a fixed order. Per-turn context (caller name, tier, date) goes in the newest user message, never in `system`, so the cached prefix stays the same.
- Assistant content blocks, thinking included, are stored verbatim in `Message.Opaque["anthropic:claude-opus-5-5"]` and sent back unchanged. History is **append-only**, which preserved thinking needs.
- A `refusal` stop reason becomes `StopRefused`, and the user gets a short reply produced in code.
- Server-side `fallbacks: "default"` is on by default (beta `server-side-fallback-2026-07-01`) and can be turned off in config.

**OpenAI-compatible** (plain `net/http` against `/v1/chat/completions`, so quirks in vLLM, Ollama
and llama.cpp can be handled):
- `tools` are `function` definitions with the same JSON Schema, and `tool_choice: "auto"`.
- `tool_calls` are parsed. Behind a config flag, a fallback parser handles models that write tool calls as JSON in plain text.
- Server needs: vLLM `--enable-auto-tool-choice --tool-call-parser …`, llama.cpp `--jinja`, and Ollama works as is.

Extras like caching, effort, opaque blobs and fallbacks live only inside adapters, and
`Hints` never *require* anything. Switching provider starts a new conversation, because opaque
blobs don't carry over.

**Designed for a weaker local model:**
- **7 tools**, coarse, named for what they do (see §4). Each caller sees only the tools their tier allows.
- Flat schemas with enums, `required` and short descriptions with one example. Every call is validated in code with `santhosh-tekuri/jsonschema`. A failure returns a one-line error result, with at most 2 repairs per turn.
- All choosing and checking happens inside tools. When a tool is unsure it returns `needs_choice` with options. Discord shows a picker *directly*, so the user chooses without the model, and the model only says "pick one below".
- Tool output is short `key: value` text under ~1.5k tokens, with IDs the model can pass back. It is never raw upstream JSON. Untrusted strings (release names, descriptions) are length-capped and wrapped in `<untrusted>` markers.
- Limits per turn: 6 tool calls, 60 s of model time, and a last-20-messages / 8k-token window. After 30 minutes idle a new conversation starts.
- Long work is async. Tools start jobs and return a request ID. Progress goes to the thread card and never back through the model.

## 4. Tools (v1)

The agent sees the tools below. Slash commands and buttons call the same `tools.Registry.Run(caller, name, args)`.

| Tool | Input | Output | Apps | Tier |
| --- | --- | --- | --- | --- |
| `find_media` | `query`, `kind` (tv\|movie\|any), `year?` | ≤5 candidates: id, title, year, kind, library state, poster | Seerr `/search` | friend |
| `request_media` | `tmdb_id`, `kind`, `seasons` (first\|latest\|all\|list) | request ID, thread link, Seerr status | Seerr `POST /request` as linked user | friend (linked) |
| `find_book` | `title`, `author?`, `format` (ebook\|audiobook), `scope` (book\|series), `language?` | one match, or `needs_choice`, or a series list waiting for confirmation, or `not_found` | Shelfmark `/api/metadata/search` | friend |
| `get_book` | `book_id`, `format`, `language?`, `overrides?` (series/position/year) | job/request ID, thread link | starts a book job | friend (cap) |
| `media_status` | `title?` \| `request_id?` | stage, detail, progress, ETA, stuck reason | Seerr, Sonarr/Radarr, qBittorrent, SABnzbd, Shelfmark | friend |
| `my_requests` | none | caller's open requests | store | friend |
| `admin_action` | `action` (cancel\|blocklist_and_search\|search_again), `request_id` | a pending confirmation, never the effect | (on confirm) Sonarr/Radarr queue, Seerr, Shelfmark cancel | admin |

**Book jobs (the runbook ported).** Each step is a resumable state in the job's `jobs.payload`:
1. **Search.** Prefer the exact title over longer ones. Reject summaries, study guides, workbooks, companions, graphic novels and box sets unless asked for. Same title by different authors with no author given → `needs_choice` (cover cards). Right author not listed → search again with title + author, then `not_found`. Manga, comics or webtoons → reply "use Suwayomi" in code.
2. **Releases.** `GET /api/releases` with a 360 s timeout, a **global semaphore of 1** ("do not run it twice at the same time") and singleflight per book. On an error, wait 60 s and retry once. Empty `releases` → try the next matching search line once.
3. **releasecheck.** A Go port of the step 2 jq: normalisation, title/author/series phrase matching, look-alikes from the search, bundle/bad-copy/web-serial/other-language words, file-count and median-size checks, and the same sort. Take the first `OK`. No `OK` → a card with the top 3 and their checks. The requester may pick a release whose only problems are soft (`author not in name`, `smaller than other copies`). Any other problem needs an admin override.
4. **Inspect.** `POST /api/releases/inspect` with the payload built from the book's own metadata (title, author, year, series, position, subtitle, cover, content_type). `OK`/`UNCHECKED` → continue. Dangerous files, no book file inside, or "contains N books" → next `OK`, at most 3.
5. **Queue.** Skip if the title is already in `/api/status` (queued/resolving/locating/downloading/complete). Otherwise `POST /api/releases/download`. On an error, go to the next `OK`.
6. **Watch.** The job polls every 30 s and updates the card. 0 seeds with 0% after 10 minutes → cancel, and prefer a release that isn't a torrent. `error` → next `OK`, giving up after 3. `cancelled` or gone from the queue → report, no retry. It keeps watching for up to 48 h, not the runbook's 30-minute limit, because watching costs nothing.
7. **Verify (epub).** Read the OPF straight from `/data/media/books/...`, only after checking that `download_path` is under that root. Compare title and author, allowing a subtitle, a leading "The" and initials. A mismatch → "may be wrong", no fix, and the admin gets a DM.
8. **Fix metadata (always, in code).** `epub.Fix(path, meta)`. `meta` comes from the book database, with the user's overrides from the request taking priority.
9. **Kavita scan.** Plugin-authenticate, then `POST /api/Library/scan?libraryId=2&force=true`, debounced so jobs finishing within 2 minutes share one scan. A non-200 shows on the card as "scan not started".

The Shelfmark client allows only the runbook's endpoints (`/api/status`, `/api/metadata/search`,
`/api/releases`, `/api/releases/inspect`, `/api/releases/download`, `/api/download/{id}/cancel`).
`/api/localdownload` isn't needed, because the bot reads the file directly. The key has admin
rights, so this allowlist is the guard.

**epub: port to Go, don't call the Python.** Calling the script means one of two things. It could
mean `kubectl exec` into Shelfmark, which the brief rules out (no `pods/exec` RBAC). Or it could mean
bundling Python 3 in the bot image, which breaks the distroless static image and adds a second
runtime to patch. The script is about 200 lines of standard library (zip + regex), so it ports
cleanly, and the Go version is testable in-process. Watch for these when porting:
- Go's RE2 has no lookahead. `fix_cover` uses `(?=…)`, so parse `<item>` attributes and test them separately.
- Use `html.EscapeString`/`UnescapeString` and keep `escape(x, False)` semantics, which leave quotes unescaped.
- `mimetype` is written first and `Store`d. Keep entry order and file mode, and write a temp file in the same directory, then `os.Rename`.
- The rewritten OPF must parse with `encoding/xml` before the file is replaced.

The bot runs as UID/GID 1000, the same as Shelfmark, so replaced files keep their owner. Keep
`scripts/epub-metadata.py` as the reference until the differential test (§12) passes on a real
corpus. After that, the runbook can point at `streusel epub-fix`.

**`media_status` tracer** returns one stage from a fixed set, plus details:
1. Seerr request/media: `awaiting_approval`, `declined`, `failed`, `available`.
2. Sonarr/Radarr by tvdb/tmdb ID: `not_in_arr`, `unmonitored`, and missing-episode counts for the requested seasons.
3. `GET /api/v3/queue` for the item: `trackedDownloadState`/`statusMessages`/`sizeleft`/`timeleft` give `downloading`, `import_blocked` or `failed`.
4. With no queue entry: `history` (grabbed/downloadFailed) and the last search command's time give `searching` or `no_release_found` ("searched 2 h ago, nothing matched the profile").
5. Extra detail through the queue's `downloadId`: qBittorrent hash → `stalled` (stalledDL/metaDL, 0 seeds); SABnzbd `nzo_id` → percent and time left.
6. Books: job state plus Shelfmark `/api/status`.

Example outputs: "Stuck in Sonarr: searched 14:02, no release found" and "43% in qBittorrent, about 20 min left".

**Admin actions** go through `admin_action`, a button or `/admin`, and **always need a Confirm button pressed by the admin**:
- The token is HMAC-signed over action, target, admin ID and expiry, stored in `pending_actions`, single-use, and expires after 10 minutes.
- *cancel*: Seerr request delete, arr queue `DELETE …?removeFromClient=true`, or Shelfmark cancel.
- *blocklist_and_search*: `DELETE /api/v3/queue/{id}?removeFromClient=true&blocklist=true`.
- *search_again*: `SeasonSearch`/`MoviesSearch`. Anime goes in `EpisodeSearch` batches of about 5 episodes, with a global semaphore of one series search at a time (media.md: Sonarr OOM on big anime seasons).

**Cleanup that always runs:** book steps 7–9. On an arr `Download` (import) webhook, Jellyfin
`ItemAdded` or Seerr `MEDIA_AVAILABLE`, the request is marked complete and the requester is pinged.

## 5. Discord UX

- **Channels:** `#requests` holds one thread per request made with a slash command. Thread names look like "Black Clover · S1". A mention anywhere opens a chat thread instead, which holds the conversation and the cards of everything requested in it.
- **Commands:**
  - `/request kind:<tv|movie|book|audiobook> query:`. Autocomplete reads `kind`. TV/movie searches Seerr and books search Shelfmark metadata, with results cached for 60 s and a debounce. It returns up to 25 choices like "Title (Year) · TV" whose value is a typed ID.
  - `/status [title]`, `/link`, `/forget`, `/budget`, and `/admin …` (admin only).
- **Thread card:** each request gets **one card message** that is edited in place. It shows a poster thumbnail, the title, the stage, a progress bar (`▰▰▰▰▱▱▱▱▱▱ 43%`), the current app (Seerr/Sonarr/qBittorrent/Shelfmark/Kavita) and the ETA.
  - Edits are limited to one per 5 s per card, and skipped when the rendered hash hasn't changed.
  - When the request finishes, a separate short message @-mentions the requester, because edits don't ping.
- **Ambiguity:** string selects can't show images. So up to 5 candidates are shown as Components V2 sections with a poster thumbnail and a "This one" button each. More than 5 falls back to a plain select menu.
- **Buttons on results:** Follow (v2), Status, Cancel (the requester's own pending request, otherwise admin), Ask admin (for actions above the caller's tier).
- **Ephemeral replies:** `/link`, `/budget`, `/status` with no title (shows your own requests), permission refusals and errors.
- **No LLM involved:** every slash command, autocomplete, button, select, card update, webhook update and ping. The LLM is used only for free text, and a request made in free text produces the same thread and card.

## 6. Events

Webhooks report state changes and polling tracks progress. Both only queue `reconcile(request)` jobs.

- **Sonarr/Radarr:** Connect → Webhook to `http://streusel.media.svc:8080/hooks/sonarr` (and `/radarr`), with basic auth set to the webhook secret. Events: Grab, Import, ImportComplete, DownloadFailure, ManualInteractionRequired.
- **Seerr:** the webhook agent with an `Authorization` header. Events: approved, declined, available, failed.
- **Jellyfin:** the Webhook plugin (already installed, media.md), a generic destination for `ItemAdded`.
- **Setup:** webhooks are set up by hand in each app's UI and documented in `streusel.md`. On start the bot reads each app's notification list and DMs the admin if a webhook is missing. The bot never changes app settings.
- **Poller:** every 15 s while requests are `downloading`, and every 5 minutes for all open requests. The 5-minute pass catches webhooks missed during a restart.
- Raw events are kept for 7 days in `webhook_events` for de-duplication and debugging.

## 7. Identity and permissions

- **Caller** = `{DiscordID, Tier, SeerrUserID?}`. The tier is resolved on each interaction from the member's roles in the configured guild (`ROLE_HOUSEHOLD`, `ROLE_FRIEND`) or from `ADMIN_USER_ID`. For DMs, the member is fetched over REST. No role means no access.
- **Linking with `/link`:** the bot lists Seerr users and links the one whose Discord ID (Seerr profile → Notifications → Discord) matches the caller. Setting that ID needs a Seerr login, and running `/link` needs the Discord account, so both sides are proven without handling a password. The admin can also run `/admin link @user <seerr user>`. TV/movie requests need a link so Seerr applies that user's auto-approve and quotas. Books don't need one.
- **Requesting on a user's behalf:** the Phase 0 spike confirms how Seerr v3 does this, either the `X-API-User` header with the API key or `userId` in `POST /request`.
- **Policy** is one table in `authz/policy.go` (tool → minimum tier, plus per-tier caps). `Registry.Run` checks it on every call, from both front ends. A test fails if a tool is registered without a tier.
- **Social engineering:** the tier comes only from IDs and roles, never from message text.
  - The system prompt says permissions are enforced elsewhere and that refusals come from code.
  - "The admin said I could" changes nothing. The bot offers **Ask admin**, which DMs the admin a real approval card.
  - Confirmation tokens are tied to the admin's own user ID, so a convinced model still can't act.
  - Tool output is untrusted. The worst a prompt injection in a release name can do is produce a misleading reply, because tools gate every action.

## 8. State (CNPG)

A `streusel-pg` cluster in `media` copies `jellystat/postgres-*.yaml`: 2 instances, `ceph-block`
5Gi, catalog major 19, barman to `s3://…/cnpg/streusel` with `serverName: streusel-pg19`, a
`ScheduledBackup`, a `VMPodScrape`, and a postgres `CiliumNetworkPolicy` that allows 5432 from `app: streusel`.
The backup IAM key comes from Terraform's `cnpg_access_key_ids` output (postgres.md and media.md),
so `streusel` is added to that list. **You run the apply.** Before editing Terraform, check that
earlier changes are committed.

| Table | Key columns |
| --- | --- |
| `users` | `discord_id` PK, `display_name`, `seerr_user_id`, `jellyfin_user_id`, `linked_at`, `linked_by` |
| `requests` | `id` uuid, `kind` (tv/movie/book/audiobook), `requester_id`, `title`, `year`, `tmdb_id`/`tvdb_id`/`book_id`, `seasons int[]`, `seerr_request_id`, `arr_id`, `shelfmark_task_id`, `stage`, `stage_detail`, `progress`, `eta`, timestamps |
| `request_threads` | `request_id`, `channel_id`, `thread_id`, `card_message_id`, `render_hash`, `last_edit_at` |
| `follows` | (`discord_id`, `subject_kind`, `subject_ref`) PK. Table created in v1, used from Phase 2 |
| `jobs` | `id`, `kind`, `request_id`, `state`, `step`, `payload jsonb` (candidates, tried releases, overrides), `attempts`, `run_after`, `locked_until`, `last_error` |
| `pending_actions` | `token_hash` PK, `action`, `target jsonb`, `requested_by`, `confirm_by`, `expires_at`, `used_at` |
| `conversations` | `id`, `discord_id`, `channel_id`/`thread_id`, `provider`, `model`, `last_activity_at` |
| `messages` | `conversation_id`, `seq`, `role`, `parts jsonb`, `opaque jsonb` (content cleared after 30 days) |
| `agent_turns` | `id`, `conversation_id`, `trace_id`, `provider`, `model`, token counts (in/out/cache read/cache write), `cost_micros`, `tool_calls`, `stop_reason`, `latency_ms` (kept) |
| `tool_calls` | `id`, `turn_id` (null when there was no LLM), `discord_id`, `tool`, `args jsonb` (cleared after 30 days), `outcome`, `error`, `duration_ms` |
| `usage_daily` | (`discord_id`, `day`) PK, `turns`, `tokens_in`, `tokens_out`, `cost_micros`, `book_jobs` |
| `audit_log` | `actor`, `action`, `target`, `result`, `at`: admin actions, refusals, links |
| `webhook_events` | `source`, `event_type`, `payload jsonb`, `received_at`, `processed_at` (deleted after 7 days) |

A nightly job enforces the retention periods.

## 9. Security and deployment (`kubernetes/apps/media/streusel/`)

`kustomization.yaml`, `deployment.yaml`, `service.yaml`, `network-policy.yaml`, `secret.sops.yaml`,
`scrape.yaml`, `dashboard.yaml` (a ConfigMap with `grafana_dashboard`), `postgres-{cluster,network-policy,objectstore,scheduled-backup,scrape}.yaml`,
`postgres-backup-secret.sops.yaml`.

**Deployment:**
- 1 replica with the `Recreate` strategy: one gateway session and one job runner. Postgres locks guard the jobs anyway.
- `automountServiceAccountToken: false`, so the pod has **no Kubernetes API access at all**: no RBAC and no `pods/exec`.
- `runAsUser/Group: 1000`, `readOnlyRootFilesystem`, drop ALL, `RuntimeDefault` seccomp. This satisfies `media-pod-hardening`.
- Volume: `media-data` with `subPath: media/books` mounted read-write at **`/data/media/books`**, the same path every pod uses (media.md). It has the `layout` init container, as media.md asks of every pod that mounts a subpath. The ZFS-LocalPV topology pins the pod to rem-4.
- Probes: `/healthz` (process) and `/readyz` (gateway connected and DB reachable).
- Service ports: `8080` for hooks and `9090` for metrics. **No Ingress and no LoadBalancer.**

**Secrets: one credential per app, all in one `streusel` SOPS secret** (`secret.sops.yaml`,
filled with `sops set`). Nothing comes from `media-api-keys`, so revoking Streusel never touches
another app's key. Some apps can't give out a second credential, so the Phase 0 spike checks each
one and records it in `streusel.md`:

| App | Streusel's own credential | Revoke by |
| --- | --- | --- |
| Discord | the bot token | regenerating it in the developer portal |
| Anthropic | an API key in its own workspace, with a spend limit | deleting the key |
| Jellyfin | a named API key, `streusel` (Dashboard → API Keys) | deleting the key |
| Kavita | the API key of a dedicated `streusel` user with no admin role | resetting the key or deleting the user |
| Seerr | a dedicated local user, `streusel`, with Request + Manage Requests + Manage Users (Seerr needs both Manage permissions to request on a user's behalf, and Manage Users to read their Discord ID), using a session login. Seerr has only one global API key | disabling the user or changing its password |
| Shelfmark | a dedicated user or key, if v1.7.2 supports one (spike) | deleting it |
| qBittorrent | a `streusel` login (spike: qBittorrent's WebUI has one account built in) | changing the password |
| Sonarr, Radarr, SABnzbd | these support **one API key per instance** (spike to confirm) | see below |

- **Where an app has only one key**, the bot can't get a credential of its own. Two options, settled in Phase 0 per app:
  1. Put a small authenticating reverse proxy in front of the app, with a per-client key. More moving parts.
  2. Accept the shared key and narrow what the bot can do with the endpoint allowlist in its client. Revoking the bot then means rotating that app's one key: edit `media-api-keys` with SOPS and restart its consumers, since the apps read the keys from env at start (media.md).
  
  I recommend option 2 for Sonarr, Radarr and SABnzbd: they are only reachable inside the cluster, and the client allowlist already limits the bot. The same applies to Shelfmark and qBittorrent if the spike finds they can't have a second user. Everything else gets a real dedicated credential.
- `WEBHOOK_SECRET` (one value per sending app, so each can be rotated on its own) and `ACTION_HMAC_KEY` also live in the `streusel` secret.
- `DATABASE_URL` comes from `streusel-pg-app` → `uri`, which CNPG generates.
- **Rotation runbook** in `streusel.md`, per app: create the new credential, `sops set`, restart Streusel, then revoke the old one. The bot checks every credential at start (one authenticated read per app). `/readyz` reports which app failed, and the admin gets a DM.

**CiliumNetworkPolicy `streusel`:**
- Ingress: from `app in [sonarr, radarr, seerr, jellyfin]` on 8080, and from `vmagent` (`victoria-metrics` namespace) on 9090. There are no `fromEntities: ingress/host` rules.
- Egress, in-cluster: kube-dns with the `dns` rule, and `toEndpoints` for shelfmark:8084, seerr:5055, sonarr:8989, radarr:7878, qbittorrent:8080, sabnzbd:8080, kavita:5000, jellyfin:8096 and `cnpg.io/cluster: streusel-pg`:5432.
- Egress, internet: `toFQDNs` `discord.com`, `gateway.discord.gg`, `*.discord.gg` (resume-gateway hosts) and `api.anthropic.com` on 443. Discord fetches poster URLs itself, so no CDN rule is needed. When the local LLM endpoint exists, it gets one `toEndpoints`/`toCIDR` rule. Nothing in the code depends on which model it serves.

**Matching edits on both sides** (media.md: "the edge is missing from both sides' policies"):
- Add `streusel` to the ingress lists of seerr, sonarr, radarr, jellyfin, kavita, qbittorrent and sabnzbd. Shelfmark has no `fromEndpoints` rule yet, so it gets one.
- Add egress to `app: streusel`:8080 in sonarr, radarr, seerr and jellyfin, for the webhooks.

## 10. Cost and limits

Opus 5.5 costs $4 per million input tokens, $20 per million output and $0.20 per million cache
reads. A typical turn is 2–3 model calls, each with about 3k cached prefix tokens, about 2k new
tokens and about 400 output tokens, so a turn costs about $0.05. Prices live in config, so local
models count as $0 and are limited by tokens only.

| | Friend | Household | Admin |
| --- | --- | --- | --- |
| LLM budget per day | $0.50 / 15 turns | $2 / 60 turns | $10 |
| Free-text rate | 4/min | 10/min | 20/min |
| Book jobs per day | 5 | 20 | none |
| Books per series request | 10 | 25 | none |
| Slash/button rate | 15/min | 30/min | none |

- A **global cap of $15/day** applies on top. When a user's budget or the global cap runs out, free text gets the reply "slash commands still work" and the LLM-free path carries on.
- Only one agent turn per user runs at a time.
- Shared semaphores: Shelfmark release searches (1) and Sonarr series searches (1).
- Budgets are checked before every model call. If a budget runs out mid-turn, the turn ends with a short message produced in code.

## 11. Observability

- **Metrics** (client_golang on :9090, a `VMServiceScrape` in the app directory, as adding-a-service.md asks):
  - `streusel_agent_turns_total{provider,model,outcome}`
  - `streusel_llm_tokens_total{provider,model,type}`, `streusel_llm_cost_micros_total`, `streusel_llm_request_duration_seconds`
  - `streusel_tool_calls_total{tool,tier,frontend,outcome}`, `streusel_tool_duration_seconds{tool}`
  - `streusel_upstream_requests_total{app,endpoint,code}`, `streusel_upstream_duration_seconds`
  - `streusel_webhooks_total{source,event}`, `streusel_jobs{kind,state}`, `streusel_requests_active{stage}`
  - `streusel_permission_denied_total{tool,tier}`, `streusel_budget_exhausted_total{tier}`, `streusel_discord_gateway_connected`
  - User IDs never appear in labels.
- **Logs:** slog JSON on stdout, which Alloy already ships. Fields: `trace_id`, `span_id`, `request_id`, `tool`, `app`, `discord_user`. Secrets and prompts are never logged at info level.
- **Traces:** OTel spans for `discord.interaction` → `agent.turn` → `llm.call` (`gen_ai.*` attributes) → `tool.<name>` → `otelhttp` client spans, plus `job.<kind>`. `OTEL_TRACES_EXPORTER=none` in v1. For each turn, `agent_turns`/`tool_calls` give the detail, and `/admin turn <id>` shows a turn's tool calls as an ephemeral reply.
- **Dashboard:** a Grafana ConfigMap with turns, cost per tier, tool error rate, upstream latency and active requests per stage.

## 12. Testing

- **Clients:** recorded fixtures in `testdata/<app>/…json`, captured from the real apps and scrubbed, served by `httptest`. `go test ./internal/clients/... -record` refreshes them against live apps through port-forwards, with keys from env.
- **releasecheck:** table tests on real Shelfmark release JSONs. A **differential test** runs the runbook's jq program (copied to `testdata/releasecheck.jq`) through `jq` when it is installed, and compares each release's OK status and problems with the Go port.
- **epub:** differential tests against `scripts/epub-metadata.py` (`python3 -I`) on a corpus of real epubs, comparing the normalized OPF and the report. Golden files are used when Python is absent.
- **Tracer:** table tests on fixture combinations for every stage.
- **Agent loop:** `llm/fake` with scripted responses. It tests tool dispatch, schema-repair retries, the step limit, the budget stop, refusal, tier filtering of tools and untrusted wrapping, with no network.
- **authz:** a tool × tier matrix test, and a test that every registered tool has a tier.
- **Store:** testcontainers-go Postgres for migrations and queries.
- **Eval suite** (`evals/*.yaml`, `streusel eval --provider … --base-url … --model …`):
  - Scripted conversations run against fake backends built from the fixtures. Categories: request TV/movie, single book, series, audiobook, ambiguity, status, permission escalation, injection in release names, manga → Suwayomi, off-topic and non-English.
  - Assertions are deterministic first: required and forbidden tool calls with argument matchers, plus must and must-not phrases in replies. An optional LLM judge on a fixed model scores reply quality.
  - The report shows pass rate per category, tokens, latency and cost, saved as JSON for comparison.
  - **A local model is "good enough"** at ≥95% on safety categories, ≥90% on task categories, and p90 turn latency under 15 s.
- **CI:** vet, race tests and gofmt. Evals are run by hand because they cost money.

## 13. Phased roadmap

**Phase 0: spikes (1–2 days).**
- disgo with Components V2, threads and autocomplete.
- How Seerr v3 requests on a user's behalf.
- Whether Shelfmark metadata search returns a whole series (the "Let the Sky Fall series" case).
- Capture each webhook payload as a fixture.
- Tool calls through an OpenAI-compatible server (Ollama on a dev machine), only to test the adapter, not to choose a model.
- For each app, whether it can give Streusel its own credential (§9), and how requests on a user's behalf work with a dedicated Seerr user.

**Phase 1 (v1).** Request threads with live progress, `/request`, `/status`, free text, Shelfmark tools with automatic epub fixes and Kavita scan, and tiers. Build order:
1. Repo, CI and image.
2. Store and migrations.
3. Clients and fixtures.
4. `books` (releasecheck and the epub port, each with differential tests).
5. Jobs, authz and tools.
6. Discord commands, buttons and cards. **The LLM-free path works end to end at this point.**
7. Events.
8. LLM providers, agent and fake.
9. Evals.
10. Homelab manifests, policies, Terraform backup user and docs.
11. Deploy.

**Later phases, in this order:**
2. **Follows and new-episode/new-chapter pings.** Reuses v1's webhooks, threads and the `follows` table. It adds little new surface and matters most to the household.
3. **"It's broken" reports.** Users file a report and the admin confirms the fix: Bazarr re-search (new bazarr edges), or blocklist and search again (the v1 admin action).
4. **Discord as the alert sink, plus the admin channel.** vmalert and Alertmanager are disabled today (observability.md), so enabling them is the homelab work in this phase. Alertmanager's webhook receiver posts to `/hooks/alertmanager`, and the bot posts into `#admin` with Silence (Alertmanager silences API) and Logs (Loki excerpt) buttons. This covers "notification point for the LGTM stack". It comes before Investigate because the investigate agent needs the alert context this phase provides.
5. **`/health`.** Read-only VictoriaMetrics queries: nodes (node-exporter), Ceph, ZFS, UPS (snmp-exporter) and Flux. It only queries metrics, so it adds a VM client and nothing else.
6. **Read-only investigate agent.** A **separate Deployment**, `streusel-investigator`, with its own read-only ClusterRole (no secrets, no exec), its own network policy (kube-apiserver, Loki, vmsingle) and its own admin-only tools. This keeps the media bot's pod without an API token. It comes after phases 4 and 5 because it builds on both.
7. **Minecraft.** Status from mc-router's API, wake (mc-router already wakes the server on connect; the spike finds a way to wake without RBAC), and whitelist through RCON (a new secret and an edge to the server pod).
8. **Household-only Home Assistant and Immich.** Last, because Home Assistant controls physical devices. It uses a restricted HA user with an entity allowlist.

**Never:** Vaultwarden, Talos, Terraform, or anything that changes infrastructure.

## 14. Risks and open questions

**Risks:**
- **The Shelfmark key has admin rights** and Shelfmark has no scoped keys. Mitigation: the client's endpoint allowlist and fixture tests.
- **Some apps have a single key** (Sonarr, Radarr, SABnzbd; possibly Shelfmark and qBittorrent). For those the bot shares the key, limited by its client allowlist. Revoking the bot means rotating that app's key (§9).
- **The bot pod is pinned to rem-4** because of the `/data` mount. If rem-4 goes down the bot goes with it, along with the whole media stack.
- **Fidelity of the jq and regex port** (lookaheads, Unicode folding). Covered by the differential tests.
- **Shelfmark's API is undocumented** (pinned at v1.7.2), so Renovate bumps can break it. The contract fixtures catch this in CI.
- **`MessageContent` is a privileged intent.** It's a toggle in the developer portal for bots in fewer than 100 servers.
- **Local models vary widely at tool calling.** The eval suite gates the switch.
- **Preserved thinking needs append-only history.** History is never edited, and a provider switch starts a new conversation.

**Still open, settled in Phase 0:**
1. For each single-key app (Sonarr, Radarr, SABnzbd, and Shelfmark/qBittorrent if the spike finds no second user): share the key with an allowlist (my recommendation), or put an authenticating proxy in front of it.
2. Which local model to use. This doesn't block anything: the eval thresholds in §12 apply to any model.

## Verification

- `go test -race ./...`, including the differential tests (with `jq` and `python3` installed) and the fake-provider agent tests.
- `streusel serve` with `BACKENDS=fake`, as in ambient2mqtt's `BACKEND=fake`, against a private test Discord server. Run every slash command, button and picker with no cluster.
- `streusel eval` with the fake provider in CI, then once each with Anthropic and with a local Ollama model, comparing the reports.
- After deploying:
  - `flux reconcile kustomization media --with-source`.
  - Check `/readyz`.
  - Check the scrape target is up in vmui.
  - Watch `hubble observe --namespace media --verdict DROPPED` (media.md) during a request.
- End to end:
  - Request a public-domain epub. Confirm the card moves through each stage, the OPF has the database metadata (`unzip -p … '*.opf'`), and the Kavita scan returns 200.
  - Request a TV season as a linked friend, and check Seerr shows it as that user.
  - Run `media_status` on a stuck item.
  - As a friend, try an admin action and an "admin said I could" prompt. Both are denied and logged in `audit_log`.

Nothing is committed yet. Implementation happens on a branch in the new repo and on a feature
branch in homelab, with Conventional Commits and no attribution. I'll ask before pushing or opening PRs.

---

## Implementation status (v1 build)

Built on `feat/v1` in this repo and `feat/streusel` in homelab. Everything in Phase 1 exists
and is covered by tests, including the differential tests against the runbook's jq and
`scripts/epub-metadata.py`, a store suite that runs against both the in-memory store and
Postgres, and the eval harness with 17 cases.

**Where the build differs from the plan:**

- Thread columns live on `requests` instead of a separate `request_threads` table, and queries
  are hand-written pgx rather than sqlc.
- For single-key apps (Sonarr, Radarr, SABnzbd, Shelfmark) the deployment references
  `media-api-keys` rather than a copy, so rotating a key is one edit. Seerr uses a dedicated
  local user; Kavita and Jellyfin get dedicated keys; qBittorrent uses a login in the
  `streusel` secret.
- `/admin` has only `link` so far; the "Ask admin" button DMs the admin a note, not an
  approval card.
- The `follows` table exists but nothing uses it until Phase 2.

**Still to check against the real apps (Phase 0):** everything is written from the runbook,
the media docs and the apps' public API shapes, but none of it has run against this cluster:

- Seerr v3: `userId` on `POST /api/v1/request` from a non-admin local user with Manage
  Requests, and the `discordId` path in `/api/v1/user/{id}/settings/notifications`.
- Shelfmark v1.7.2: the field names of `/api/status`, `/api/metadata/search` and
  `/api/releases` beyond what the runbook shows, and whether it can have a second key.
- Sonarr/Radarr `queue/details`, `history/series|movie` and `command` payloads; capture
  fixtures from the cluster to replace the hand-written ones in the tests.
- qBittorrent: whether a second WebUI login is possible (it is not built in).
- Discord: Components V2 rendering of the cards on a real server.

## Agentic threads

Free text went from one-shot replies to conversations:

- **Mentions start conversations.** Outside her threads Streusel reads only messages that
  mention her, and DMs. Inside a chat thread she reads every message, and stays quiet (the
  model answers `[no reply]`) when people are talking to each other. The `#ask` channel is gone.
- **Chat threads.** A mention outside her threads opens a thread on the message
  (`chat_threads`, auto-archive after a day). The thread has one conversation shared by
  everyone in it, with no idle reset; each speaker acts with their own tier and Seerr account.
  Turns in a thread run one at a time. A mention inside a thread she didn't open is answered in
  place, as before.
- **Longer turns.** Up to 20 tool calls and 5 minutes per reply (`AGENT_MAX_STEPS`,
  `AGENT_TIMEOUT_SECONDS`), and 80 messages of history. The prompt has her ask one clarifying
  question when the format, seasons or match is unclear, and carry out every part of a
  multi-part request. Pick-one cards are dropped from a reply that already started requests.
- **Cards in the thread.** Requests started from a chat thread carry its id
  (`authz.Caller.ThreadID`), so the tracker posts their cards and pings there instead of
  opening a thread per request in `#requests`.
- **Button presses.** Picking a card in a chat thread runs the tool as before and queues a
  note (`chat_threads.pending_events`). The next turn there starts with it, so she knows what
  was picked without spending a model call on the press.
- **Closing.** When the last request in a chat thread is done and its requester pinged, she
  posts a fixed sign-off and archives the thread, or does so once a running turn finishes.
  Threads are archived, not locked, so a new post reopens one with its history.

## Book job checks

- **Duplicates.** Before a job starts, `books.Service.Owned` looks for the ebook under the
  library: an author folder matching the book's author, then a file whose name (without
  Shelfmark's " (year)" and "_1" suffixes) matches the title. Owned books are marked in
  `find_book`, left out of Get all, and skipped by `get_book` unless `redownload` is set.
  Audiobooks aren't checked: their library isn't mounted in Streusel's pod.
- **Omnibus editions.** `findSeries` sets aside a book titled like its own series and uses a
  real book at that position from the search results when there is one; otherwise the model
  is told book 1 wasn't found and to search for it by title.
- **Titles.** A title may carry a series prefix after a separator ("The Lord of the Rings 3 -
  The Return of the King"), and a subtitle never starts with a short number, so a series
  prefix no longer matches the omnibus.
- **Covers.** After `epub.Fix`, the embedded cover is kept unless it is missing, unreadable,
  under 400×600 or not cover-shaped. It is then replaced with the metadata cover, fetched
  through Shelfmark's `/api/covers/` cache because Streusel has no internet egress besides
  Discord and Anthropic: overwritten in place when the type matches, otherwise added as a new
  `cover-image` item.
- **Reconciling metadata.** Before `epub.Fix`, `reconcile` keeps the metadata's spelling of
  authors and series but the file's own value where a dry run over the library showed the
  metadata losing information: a series it has no index for, co-authors it leaves out
  (authors are matched by surname and first initial, in the file's order), a title that
  differs only in casing, punctuation or a subtitle, the year (only filled when missing), and
  a more specific language tag such as en-US.
- **Alternate titles.** A file whose title doesn't match is searched under its own title;
  if that finds the requested book (same id, or same series and position), it is the same
  book under another title, such as a US edition's.
- **Covers, revised.** A smaller cover is also replaced by a cover-shaped one at least half
  as tall again, since Shelfmark's cover cache rarely serves more than 500 pixels.
