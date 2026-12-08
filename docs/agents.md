# Agent Support

NexBox invokes agent CLIs on the machine where it runs. It does not include a model service or replace CLI authentication and provider configuration. Configure each CLI under the same system account that runs NexBox.

## Integrations

| Agent | CLI | Protocol | Model switching within a session | Forking | Follow-up messages while running |
| --- | --- | --- | --- | --- | --- |
| Claude Code | `claude` | SDK control / stream-json | Supported | Supported | Supported |
| Codex | `codex` | app-server JSON-RPC | Supported | Supported | Supported |
| Pi | `pi` | RPC + NexBox extension | Supported | Supported | Supported |
| Antigravity | `agy` | ACP v1 stdio | Supported | Latest completed reply only | Supported |
| Kimi Code | `kimi` | ACP stdio | Supported | Latest completed turn only | Queued |
| ZeroClaw | `zeroclaw` | ACP stdio | New sessions only | Not supported | Queued |
| Crush | `crush` | Native HTTP / SSE | Supported | Not supported | Queued |

The interface follows the capabilities declared by each adapter. CLI versions, models, and native capabilities may differ. When reporting compatibility issues, include the CLI version and NexBox build version.

Antigravity, Kimi, ZeroClaw, and Crush executables are detected at startup and are not registered if missing. Claude Code, Codex, and Pi also require their respective CLIs to start conversations. Restart NexBox after installing a CLI or changing the service process environment.

## Models and Configuration

- **Claude Code / Codex**: Use native model catalogs; authentication is managed by the CLI.
- **Pi**: Reads Pi configuration and the selected model catalog. When no catalog is explicitly configured, Pi uses its default model. The NexBox extension supports injecting HTTP MCP connections; stdio MCP is not currently supported through this extension.

For explicitly enabled Pi models, NexBox asks Pi for each model's supported thinking levels and context window. Select the thinking level in the model menu; NexBox initially selects the first available level. Pi continues to manage context compaction. Its model catalog can be refreshed with `pi update --models`.
- **Kimi Code**: Model aliases come from `kimi provider list --json`. Kimi manages the default model and session persistence. ACP has no historical turn selector, so exact forks are available only from the latest completed turn.
- **Antigravity**: Use an [Antigravity CLI release with native ACP](https://antigravity.google/docs/cli/acp/) and run `agy acp --login` as the NexBox service user, or configure authentication in the service environment as described in [Google's ACP guide](https://antigravity.google/docs/ide/extensions/acp/#authentication). NexBox starts the CLI with `--dangerously-skip-permissions` and no `--sandbox` flag so tools can run without routine approvals. Agent questions still appear in chat. The CLI supplies the model catalog without a model prompt. NexBox attaches built-in tools, Chrome DevTools when enabled, and installed HTTP and stdio MCP servers via ACP.
- **Antigravity skills and plugins**: The CLI discovers native workspace and personal skills. NexBox also exposes Marketplace skills installed globally or for the current project through a temporary workspace directory, including when the session runs in a Git worktree. The CLI loads native Antigravity plugins from its supported paths. NexBox Marketplace plugin injection currently uses Claude Code's plugin format and is only wired to Claude Code.
- **ZeroClaw**: Model selector entries correspond to agent aliases from `zeroclaw agents list`. ZeroClaw determines each alias's model, provider, and execution policy. Aliases are passed unchanged to the native protocol, and multiple aliases can be configured.
- **Crush**: Reads providers and models from native configuration rather than a full online model catalog. Existing sessions support model switching. NexBox manages the native service process on demand.

Optional CLI path environment variables:

| Variable | Purpose |
| --- | --- |
| `NEXBOX_PI_CLI` | Pi executable |
| `NEXBOX_AGY_CLI` | Antigravity executable |
| `NEXBOX_KIMI_CLI` | Kimi executable |
| `NEXBOX_ZEROCLAW_CLI` | ZeroClaw executable |
| `NEXBOX_ZEROCLAW_AGENT` | Explicit ZeroClaw alias selection |
| `NEXBOX_CRUSH_CLI` | Crush executable |

Native CLI environment variables follow each CLI's own rules. Manage authentication and model configuration through the corresponding CLI. Do not put personal credentials in source code or committed configuration examples.

## Sessions and Forking

NexBox session IDs differ from native agent session IDs. Adapters store native continuation identifiers and, where supported, checkpoints for completed responses.

Antigravity CLI 1.5.23 and later can fork from the latest completed reply. NexBox checks the native conversation against that reply and creates the native fork immediately. The parent can then continue independently. Antigravity's native fork copies the whole conversation, so earlier replies cannot be forked. Replies recorded before NexBox stored Antigravity checkpoints must match a unique reply in the native history.

Forking copies conversation history up to the selected response, but inherits the parent session's **current** working directory, including uncommitted and untracked files. It does not roll back files or create another branch or worktree. Subsequent conversations are independent, while file changes remain visible to both sessions.

## Import CLI Conversations

Use **Import CLI sessions** in a project's sidebar menu to import Claude Code or Codex conversations recorded for that project's directory. Choose an agent, select conversations, and import them. The list loads in pages and excludes conversations already present, including those in the trash.

NexBox reads the native history under the system account running the service. Imported conversations retain text, available tool activity, usage, and supported fork checkpoints; the next message resumes the native session. Importing does not restore historical files or create a worktree. Other agents do not currently support history import.

If another Codex process holds the native session, NexBox reports that it is busy and preserves its continuation ID. Release that process before retrying.

## Browser Tools and Background Tasks

The Claude Code, Codex, Kimi, and Antigravity adapters currently declare Chrome tool support. Sessions can use a NexBox-managed browser or connect to an external Chrome instance.

Visible subagent events depend on the native protocol. Kimi and Antigravity use per-turn ACP processes, so background work that depends on a live process ends when the process closes.

## Adding an Adapter

Put the CLI adapter, its protocol types, tests and embedded assets in its own package under `server/agent/`. Implement `agent.Agent` and use its capability flags for features such as forking or interjection. Implement `agent.ModelCatalog` or `agent.SessionImporter` to expose model selection or CLI history import.

Add the constructor and startup configuration to `server/agent/registry/registry.go`. The registry controls executable detection and picker order. The API discovers history import through the adapter interface and passes the supported backends to the frontend.

Reusable ACP transport, diff and transcript helpers live under `server/agent/internal/`. Keep native protocol handling with its adapter so the shared API depends only on the agent interfaces. From `server/`, run `go test ./agent/...` for all adapter tests.
