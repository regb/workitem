---
title: Remaining subscription quota
description: Show remaining Claude, Codex, OpenCode Go, and Antigravity quota in text or JSON.
---

```bash
wi usage
wi usage --json
wi usage --provider opencode-go --refresh
```

`wi usage` shows how much of each subscription's quota is left: Claude, OpenAI through Codex, OpenCode Go, which Pi can use, and Antigravity, Google's `agy` CLI. It reports subscriptions, not agent profiles: Pi is a harness without a subscription of its own, and one Pi profile may use several accounts. Each subscription is read through its own native client, which keeps its login; Antigravity, which has no such command, is the one exception (see below). It does not track tokens, sessions, history, or costs, and never sends model prompts; the tokens your items used are in [Token usage and cost](../../concepts/token-usage/). No repository, execution driver, or tmux is involved. Pi credentials are not inspected or reused.

It is a bundled plugin, installed with wi as `wi-usage`. Enable it in Wi's configuration file:

```toml
[plugins.usage]
enabled = true
```

`wi usage` then runs it; `wi usage show` is the same. The web Settings → Usage page shows the same results, with a Refresh button. `wi usage` runs the plugin itself. The daemon runs it too, as the same user: it checks every five minutes while its [API](../api/) is in use, answers `SystemService.GetUsage` from the last check, which the web page shows, and uses it for [usage blockers](../../concepts/lifecycle/#usage-limits).

## Text summary

Default output groups quota by provider and period:

```text
Remaining subscription quota.
Claude
  5-hour  [███████░░░]      76% left  resets in 1h 9m
  Weekly  [██████░░░░]      60% left  resets in 4d 11h

OpenCode Go
  5-hour   [█████████░]   98.37% left  resets in 1h 33m
  Weekly   [█████████░]   96.76% left  resets in 11h 29m
  Monthly  [█████████░]    95.5% left  resets in 12d 23h

Antigravity
  Weekly · Gemini Models          [█████████░]   99.97% left  resets in 6d 23h
  5-hour · Gemini Models          [█████████░]   99.88% left  resets in 4h 51m
  Weekly · Claude and GPT models  [██████████]     100% left  reset unknown
  5-hour · Claude and GPT models  [██████████]     100% left  reset unknown
  Weekly · Gemini 4 Argon         [██████████]     100% left  reset unknown
```

Filled bars mean **remaining** quota. Segments round down; percentages keep up to two decimal places without rounding small positive values to exhausted or full quota. Unknown values have no bar. Missing resets say `reset unknown`. Countdown values use the current clock and stored reset time.

Model/surface scopes and distinct native buckets retain their labels. Multiple accounts under one provider display their IDs. Stale results include an observation-age warning; errors include a short explanation.

## Commands and sources

| Option | Meaning |
| --- | --- |
| `--json` | Return the versioned JSON envelope below |
| `--provider NAME` | Select `anthropic`/`claude`, `openai`/`codex`, `opencode-go`/`opencode`, or `antigravity`/`agy` |
| `--account ID` | Select an account/configuration ID from JSON output |
| `--refresh` | Request a native refresh, subject to cache cooldown/backoff |

Default discovery includes only executables on absolute PATH entries. An explicit query for a missing client returns an unavailable result. Configuration for unselected clients is ignored. There is no built-in polling, status-line collector, or background task; call `wi usage --json` from your own scheduler when needed.

## JSON for automation

The schema is the same for every source:

```json
{
  "schema_version": 1,
  "results": [
    {
      "provider": "codex",
      "account": "codex:opaque-slot",
      "observed_at": "2026-10-23T17:17:08Z",
      "windows": [
        {
          "id": "codex/primary",
          "remaining_percent": 71,
          "resets_at": "2026-10-23T22:17:05Z",
          "duration_seconds": 18000
        }
      ],
      "included_usage_allowed": true
    }
  ]
}
```

- `provider` is `claude`, `codex`, `opencode-go`, or `antigravity`, regardless of the input alias.
- `account` is an opaque selectable binding, not a billing identifier. It is omitted when unknown.
- `observed_at` is when wi received the observation, not a provider-certified timestamp. Unknown observation time is `null`.
- `windows` and `results` are always arrays. Missing windows mean unknown data, never unlimited capacity.
- `remaining_percent` is 0–100 or `null`. Zero means an observed exhausted allowance. It is not an absolute token capacity.
- `resets_at` is an RFC 3339 timestamp or `null`. Unknown `duration_seconds` is also `null`.
- Optional window `scope` contains native `model` and/or `surface` labels.
- Optional `included_usage_allowed` preserves a native permission flag. An explicit `false` can block included usage even when some percentages are positive. An omitted flag is unknown; wi never infers permission from percentages.
- Optional `credits` contains `remaining`, `unlimited`, and `unit`. These are provider credit units, not token counts or estimated dollar costs.

Successful results have no status/error fields. A failed or unreliable observation includes:

```json
"error": {
  "code": "unavailable",
  "message": "Native quota query failed or timed out."
}
```

Error codes are `unsupported`, `unavailable`, `expired_auth`, and `stale`. A `stale` error accompanies `stale: true` and may retain the previous observation and quota. Other unavailable results have an empty `windows` array and no observation. Expired windows are removed rather than rolled forward as zero or full allowance. Always consider observation age and errors before automating decisions.

```bash
wi usage --json | jq '.results[] | {provider, observed_at, windows, stale, error}'
```

Provider errors return exit code 0 so one missing source does not hide another. Invalid options or unmatched account selection return 2; local configuration/cache failures return 1. Inspect per-result errors, not exit status alone.

## Native authentication and safety

**Claude Code** uses native `auth status`, followed by its local `/usage` command. Wi accepts the structured `usage_report.rate_limits` meters only after verifying the final result reports the local usage command, zero model turns, zero model API time, and zero cost. Human-readable screen text, activity recommendations, and session counters are not parsed. Use a current Claude Code version with structured usage reports; the integration was verified with v2.1.308. Native null/missing meters remain unknown, including for Team logins.

The query uses a temporary directory, disables hooks/tools/MCP and session persistence, and applies zero-turn guards. Authentication stays inside Claude Code, including its Keychain access. Explicit `CLAUDE_CONFIG_DIR` values are preserved; an unset default remains unset. Wi respects `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC`, which can suppress native quota metadata. See the [SDKUsageReport reference](https://code.claude.com/docs/en/agent-sdk/typescript#sdkusagereport).

**Codex** uses its documented `app-server --listen stdio://` protocol, verified with v0.160.0. Wi initializes the protocol, calls `account/read` with `refreshToken: false`, and reads `account/rateLimits/read`. No thread, turn, login operation, or reset-credit consumption is requested. Only the selected ChatGPT subscription login is used; other saved logins are not substituted. Native errors are sanitized. Different quota buckets are not double-counted. See the [app-server reference](https://developers.openai.com/codex/app-server).

**OpenCode Go** uses a bundled server plugin loaded under a private temporary directory with `opencode api --standalone`. No plugin is permanently installed and no existing service or configuration is changed. The plugin uses OpenCode's selected Console OAuth connection and workspace; API keys, cookies, and other saved accounts are not substituted. Go Plus is supported too. Caller configuration and XDG roots are preserved. Configuration disabling local/project plugins can prevent the bridge from loading; wi reports this rather than overriding it.

Inside OpenCode, the plugin reads `/console/api/orgs/current` and `/console/api/go/status`, verifies the workspace and subscription owner, and rechecks the selected connection before returning. Credentials, raw monetary counters, and raw HTTP errors never leave OpenCode. Percentages use server-supplied limits, not hardcoded dollar allowances. Redirects and unofficial Console origins are rejected. Identity/entitlement failures discard old data instead of retaining it as stale. No billing setting or extra-usage switch is changed.

This bridge was verified with OpenCode v2.1.4. The Console paths are observed frontend interfaces, not a documented stable quota API. Schema changes fail closed. It reports the selected account's Go subscription, not necessarily the funding of every OpenCode model request.

**Antigravity** has no command that reports quota without a model turn, so wi reads the sign-in `agy` saved in its file store, `~/.gemini/antigravity-cli/antigravity-oauth-token`, and asks Google's Cloud Code quota service (`v1internal:retrieveUserQuotaSummary`) itself. Only the access token, its expiry and the sign-in method are used. The file is opened read-only, without following a symlink, and is never written by wi: wi does not refresh the token itself, store it, cache it, log it, or include it or any response body in errors. The request is a single `POST` to the host that meters the sign-in method: `daily-cloudcode-pa.googleapis.com` for a `consumer` (personal Google account) sign-in, `cloudcode-pa.googleapis.com` for `business`. The other host answers too, but reports untouched quota, so wi never falls back to it. Redirects are not followed. Other sign-in methods, such as an API key, report `unsupported`. When the saved token has expired, wi runs `agy models` once, outside any checkout, so that `agy` renews its own sign-in, then reads the file again; listing models starts no conversation and uses no quota. Verified with `agy` 1.2.16 and 1.5.14.

The service groups models that share quota, each group with a 5-hour and a weekly window (Gemini, Claude and GPT, and Gemini Argon on some plans). The group name is the window's `scope.model`; the window `id` is the native bucket ID, such as `gemini-5h` or `3p-weekly`. A bucket without a remaining fraction is left out as unknown; an explicit zero is an observed exhausted window. A bucket nobody has used reports a reset one full window after the request, which is when it would reset if used now; wi shows that as `reset unknown`.

Limitations: `agy` renews its access token, which lasts an hour, only while it runs, hence the `agy models` run above. When that does not renew it, for example because the sign-in was revoked, wi reports `unavailable` (or the previous observation as `stale`); sign in again with `agy`. A sign-in kept only in the OS keychain is not read and reports no sign-in. The service is an internal interface, not a documented quota API: it hides the Gemini groups from clients it considers too old, so wi identifies itself with an Antigravity hub version that is observed to return every group. A change on Google's side can drop groups or fail the query; schema changes fail closed.

All native queries run outside the operator's checkout, with bounded subprocess output and lifetime. Except for Antigravity's access token above, the native clients own credential renewal; wi never exports OAuth or opens their credential files.

## Accounts

`wi usage` reads the logins of the user who runs it. The daemon also checks the quota of each [account](../../concepts/agents/#accounts), with a credential the account has on the daemon's host that can read it: a native or configuration directory credential on a host placement without isolation, such as `local`. All of an account's credentials share its quota, so that one reading serves the whole account, its agents on other placements and their usage blockers included. A native credential is the provider's own login, already in `wi usage`. A configuration directory is read as `CLAUDE_CONFIG_DIR`; the cache key is that directory, so accounts never share a cached result.

```bash
wi account usage
wi account usage claude/second --refresh
wi account usage --json
```

An API-key account (`openai-api`, `anthropic-api`, ...) has no subscription quota: it reports unknown, and wi learns its limits from its agents' limit notices. A `chatgpt` account is one quota for Codex and Pi alike: it is read through a Codex sign-in the account has on a host placement (`--driver codex --native` or `--config-dir`), and serves its Pi agents too; with only Pi logins, it reports unknown, for now. An `antigravity` login is read as `wi usage` reads agy's own sign-in, from the login file wi keeps, but wi never runs `agy` to renew it: once its access token expires, the account reports unknown until a new login. A usage blocker waits on the item's account when its agent names the account's provider: Pi names `codex` for a ChatGPT login and `claude` for an Anthropic API key.

The results come from the daemon's `GetUsage`, where each account's quota carries its `account_name`. A Claude setup-token is limited to inference (`user:inference`): it runs agents but cannot read the plan's usage, which needs the profile scope. An account whose credentials can none read usage, setup-tokens only for example, reports its quota as unknown and says plainly that its limits are known only from its agents' limit notices, whose reset the item's usage blocker waits for. wi does not run the usage command with a token. Give such an account a native or configuration directory credential on a host placement to read its usage.

## Caching and identity

Only the latest normalized quota per account/configuration binding is cached, under `$XDG_CACHE_HOME/wi/quota-v5` or `~/.cache/wi/quota-v5`, with private permissions. No usage history or coordinator events are recorded. Earlier formats are ignored. Subscriptions are queried side by side. Concurrent queries of the same one share a file lock; malformed or interrupted cache writes are rebuildable.

Normal reads reuse observations for five minutes. `--refresh` has a one-minute minimum interval. Failures back off for at least five minutes, including explicit refresh; native rate-limit hints, and Antigravity's `Retry-After`, can extend this. Wi does not retry, and apart from Antigravity's single quota request it does not make HTTP requests outside the native client.

Claude/Codex/Antigravity account IDs identify `$CLAUDE_CONFIG_DIR` or `~/.claude`, `$CODEX_HOME` or `~/.codex`, and `~/.gemini/antigravity-cli`. These are configuration slots, not verified billing identities. A login change can leave the previous observation visible until cache expiry; observation time does not prove the current login's quota.

OpenCode Go's ID also includes the native connection/workspace binding. Native selection is resolved on each read, before cache lookup/account filtering, and rechecked before returning cached data if another query held the cache meanwhile. Selecting a different account/workspace cannot reuse the previous binding's quota. Only rechecked matching identities may retain stale data after a transient failure.
