<p align="center">
  <a href="https://rune.team" aria-label="RUNE website">
    <img src=".github/assets/repo-hero.svg" alt="rune-mcp — encrypted memory tools for MCP agents" width="100%">
  </a>
</p>

<p align="center">
  <img src=".github/assets/repo-badges.svg" alt="MCP server · Go 1.26+ · Apache 2.0 · Release v1.0.0" width="790">
</p>

<p align="center">
  <a href="https://rune.team">rune.team</a> ·
  <a href="https://rune.team/docs">Documentation</a> ·
  <a href="https://github.com/CryptoLabInc/rune-mcp/releases">Releases</a>
</p>

`rune-mcp` is the session-local MCP server behind [RUNE](https://github.com/CryptoLabInc/rune). It gives an AI agent six focused tools for connecting to a team's Console, capturing durable knowledge, and recalling the context that matters later.

Most users should install the **RUNE agent integration**, not launch this binary directly. RUNE installs and supervises `rune-mcp` together with the shared [`runed`](https://github.com/CryptoLabInc/runed) embedding daemon.

## What it owns

- **A small MCP surface.** Capture, recall, diagnostics, and lifecycle tools are exposed over stdio JSON-RPC.
- **Deterministic memory records.** Captures use a compact timestamp/author/insight/context schema instead of asking the storage layer to interpret conversations.
- **Local embedding and capture encryption.** `runed` produces the embedding on the user's machine; `rune-mcp` encrypts both RMP and MM item representations with public keys supplied by the Console.
- **Capture and recall policy.** Capture encrypts and stores each record without a semantic novelty search. Separate capture calls can create duplicates; the capture result's `related` field lists similar captures and recall results from the same session, compared locally, and never filters. Transport retries reuse the original item/ID, while a new call creates a new ID; a timeout may leave the previous write outcome unknown. Do not use `recall(insight)` for deduplication, because that sends a plaintext query vector; recall refuses such a query locally (`RECALL_LOOKS_LIKE_DEDUP`) when it nearly repeats an insight captured or recalled in the same session. The session keeps up to 512 entries and drops recall results before captures. Recall results receive recency-aware reranking; results that look like the same matter are grouped locally and none is dropped. A group is ordered newest first, and labelled newer/older, only when every member has a usable record time (record times are writer-claimed; a missing or future time leaves the group in rank order without labels).
- **Recoverable session lifecycle.** Configure, activate, deactivate, boot retry, dependency reinjection, and graceful shutdown share one state model.

## MCP tools

| Tool | Purpose |
| --- | --- |
| `configure` | Redeem a `runev1_…` registration string and pin the Console connection. |
| `activate` | Start or resume the memory pipeline after configuration or deactivation. |
| `deactivate` | Pause capture and recall without deleting the existing setup. |
| `capture` | Store one self-contained insight with optional supporting context. |
| `recall` | Retrieve semantically relevant records for a natural-language query. |
| `diagnostics` | Report environment, lifecycle, Console, key, pipeline, and embedding health. |

`capture` and `recall` are available only while the pipeline is active. Lifecycle and diagnostic tools remain available so an agent can explain and recover an incomplete setup.

## How it fits together

```text
AI agent
  │  stdio / MCP
  ▼
rune-mcp ─── local UDS ─── runed
  │                         └─ Qwen3 embedding model
  │  TLS gRPC
  ▼
Rune Console
  ├─ team identity and access policy
  ├─ FHE secret-key custody and result decryption
  └─ RuneSpace connection
          └─ encrypted vector index
```

On capture, `rune-mcp` embeds the insight locally, routes it against the current centroid set, encrypts the vector into the mandatory RMP and MM forms, seals the record metadata, and sends the resulting item through the Console. The FHE secret key never enters this process.

On recall, `rune-mcp` embeds the query locally and sends the query vector to the Console. The Console requests a search filtered to the caller's scope, decrypts returned records, and returns them for local reranking. Correct scope filtering by RuneSpace remains a trust assumption; metadata authentication does not verify that filtering.

## Normal installation

Install RUNE from the agent-facing repository and configure it with the registration string from your workspace invitation:

```text
/plugin marketplace add https://github.com/CryptoLabInc/rune
/plugin install rune
/rune:configure
```

The bootstrap layer installs a compatible `rune-mcp` release and registers it with the supported agent runtime. See the [RUNE quick start](https://github.com/CryptoLabInc/rune#get-started-in-three-commands) for the complete user flow.

## Runtime state

Configuration lives below `~/.rune/`:

```text
~/.rune/
├── config.json       # Console endpoint, token storage mode, lifecycle state
├── console-ca.pem    # CA pinned from the registration string
├── keys/             # public capture-encryption key material
└── logs/             # optional runtime and boot logs
```

`keys/` holds one `<key id>@<digest>` directory per Console key set. Each session keeps reading the directory its own boot wrote, so older directories are not removed automatically. A `keys/<key id>/` directory without a digest was written by an earlier release and can be deleted once no older rune-mcp process is running.

Console tokens are stored in the OS keyring when configured that way; file-based token storage remains supported for environments without a usable keyring. Files are created with user-only permissions.

Useful environment overrides:

| Variable | Effect |
| --- | --- |
| `RUNE_STATE` | Override the configured `active` or `dormant` state for this process. |
| `RUNE_MCP_LOG_FILE` | Tee redacted logs to the default file or an explicit path. |
| `RUNE_EMBEDDER_SOCKET` | Use a non-default `runed` socket. |
| `RUNE_ENCRYPTOR_IDLE` | Control how long public-key FHE contexts remain resident after capture. |

## Security and upgrade notes

Stored item vectors are encrypted; recall query vectors remain plaintext to
Console and RuneSpace. Console operators and host root are trusted. MCP holds
its agent's payload DEK in process memory; the HE secret keys remain in Console.
The authenticated payload's `author` text is not a verified human identity.

The session ledger also keeps this session's captured and recalled insights and
their vectors in plaintext process memory: at most 512 entries, never logged,
dropped when the agent or the Console endpoint changes, and kept across
`deactivate` until the process exits. A workspace replaced behind the same
Console endpoint does not drop them yet. The recall refusal protects only text
already captured or recalled in this session; it cannot stop a recall made
before the first capture.

Read the [security boundary and coordinated upgrade guide](docs/security-upgrade.md)
and [wire specification](docs/metadata-envelope-v2.md) for v2, generation-bound
capture retries, legacy policy, and failure recovery. The source capture path
removes the plaintext novelty query, but the RUNE installer still pins MCP
v1.0.0 with its existing novelty-query behavior. These changes require a
coordinated release and client refresh; they are not yet a released upgrade.

## Development

Go 1.26.4 or newer and the platform prerequisites inherited from [`runespace-sdk`](https://github.com/CryptoLabInc/runespace-sdk) are required.

```bash
go build ./cmd/rune-mcp
go vet ./...
go test ./...
```

The server uses the official Go MCP SDK and communicates over stdio. Avoid writing protocol output to stdout; structured application logs belong on stderr.

## Repository map

| Path | Responsibility |
| --- | --- |
| [`cmd/rune-mcp/`](cmd/rune-mcp/) | Process wiring, stdio server, signals, and graceful exit. |
| [`internal/mcp/`](internal/mcp/) | Tool schemas, registration, and response shaping. |
| [`internal/service/`](internal/service/) | Capture, recall, recovery, and lifecycle orchestration. |
| [`internal/ledger/`](internal/ledger/) | This session's captures and recall results, kept in memory for local similarity hints; never logged. |
| [`internal/policy/`](internal/policy/) | UTF-8 content limits, recall reranking and similarity thresholds; the retained novelty helper is not used by capture. |
| [`internal/adapters/`](internal/adapters/) | Console, `runed`, key storage, FHE, and metadata boundaries. |
| [`internal/lifecycle/`](internal/lifecycle/) | Boot state, dependency reinjection, and shutdown coordination. |

## License

`rune-mcp` is licensed under the [Apache License 2.0](LICENSE).

<p align="center">
  Part of <a href="https://rune.team">RUNE</a> · Built by <a href="https://www.cryptolab.co.kr/">CryptoLab</a>
</p>
