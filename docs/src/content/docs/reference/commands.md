---
title: Command map
description: Find the wi command that owns each operation.
---

Run `wi help <command>` or `wi <command> --help` for complete options, safety notes, environment variables, and examples.

Every command except `wi daemon start|stop`, `wi help` and plugin commands is a client of the daemon's [API](../api/): it resolves the item you name, makes one or a few calls, and renders the answer. Operations run in the daemon, and those that take a while run as daemon jobs the command follows; interrupting the command does not stop them.

## Common recipes

Each item is one bounded task. `wi new` requires `--title TEXT` or `--untitled`. The latter uses an editable `Untitled task` title and an ID-derived slug. `--slug` overrides the default in either case. Outside a current item, select a registered `--repo NAME`. `--fresh-slot` gives the item a new slot at each claim, never a warm one another item released, and destroys its slot when released (see [Placements](../../concepts/workspaces/#a-placement-profile-is-a-trust-level)).

`new --start` creates and delegates; existing-item `start` and `resume` start the agent without a message of their own, and deliver one an earlier start could not. See the [Quick start](../../getting-started/quick-start/), [Delegation](../../guides/delegation/), and [Review workflow](../../guides/review-and-follow-up/) for examples.

Finish and close items rather than continually expanding them. Merge, close, and push are separate decisions.

## Configuration queries

| Command | Purpose |
| --- | --- |
| `wi config [show] [--json]` | Inspect global settings with built-in defaults |
| `wi config get KEY [--json]` | Query a scalar or section by dot-separated key |
| `wi config drivers [--json]` | Inspect driver definitions and defaults |
| `wi config plugins` | Inspect registered plugin options, defaults, types, and scopes |
| `wi config get KEY [--origins]` | Inspect a global value and optional extension-default provenance |

These commands are read-only. They show the daemon's effective configuration, as it read `config.toml` when it started (`SystemService.GetConfig`), and do not start an agent or extension, load checked-in project overrides, or discover installations. After editing `config.toml`, restart the daemon for its settings to apply. Repository policy is managed separately through `wi repo settings`. Opaque driver settings, custom commands, and sensitive extension values are redacted unless `--show-sensitive` is supplied. See [Configuration](../configuration/) for examples.

## Provider usage

| Command | Purpose |
| --- | --- |
| `wi usage [show] [--provider anthropic\|openai\|opencode-go\|antigravity] [--account ID] [--refresh] [--json]` | Show remaining subscription quota and reset times without model prompts or credential extraction |

| `wi account usage [PROVIDER/NAME] [--refresh] [--json]` | Show each provider account's remaining quota, checked by the daemon with the account's own credential |

`wi usage`, without one of the [token usage](#token-usage) commands, is the bundled usage plugin; enable it with `[plugins.usage] enabled = true`. It runs on the client, not in the daemon, and is not part of the API. Default text shows each subscription's quota periods with remaining-capacity bars and reset countdowns; `--json` gives the machine-readable export. Discovery uses installed Claude Code, Codex, OpenCode, and Antigravity (`agy`) clients, not Pi credentials. The aliases `claude`, `codex`, `opencode`, and `agy` are also accepted. See [Provider usage](../provider-usage/).

## Token usage

| Command | Purpose |
| --- | --- |
| `wi usage item [ITEM] [--by DIMENSION[,...]] [--tree] [--time-zone ZONE]` | Break down the tokens and cost of one item, by model by default; `--tree` lists what it delegated |
| `wi usage stats [--by DIMENSION[,...]] [--since WHEN] [--until WHEN] [--repo REPO] [--item ITEM]... [--include-delegations] [--state STATE] [--account ACCOUNT] [--provider NAME] [--harness NAME] [--model NAME] [--profile NAME] [--place NAME] [--sort keys\|amount\|tokens] [--top N] [--time-zone ZONE]` | Add up the usage of all the items you may query, over the last 30 days and by day by default |
| `wi usage prices [list]` | List the model prices, in dollars per million tokens, with their source and when they were last synced |
| `wi usage rebuild [ITEM]...` | Count conversations again from their files, each request at the price known for its time |

A dimension is `day`, `week`, `month`, `repository`, `item`, `harness`, `provider`, `account`, `profile`, `placement`, `model` or `kind`. `WHEN` is an age such as `30d`, `4w` or `12h`, a date, or `all`. These commands use the daemon's API and need no plugin. `≈` marks an estimate: what a subscription's use would have cost by the token. See [Token usage and cost](../../concepts/token-usage/).

## Accounts

| Command | Purpose |
| --- | --- |
| `wi account [list]` | List provider accounts, their credentials by placement, and the profiles that use them |
| `wi account add PROVIDER/NAME [--label LABEL]` | Add an account, such as `claude/second` or `chatgpt/me`; the provider names who bills (`claude`, `chatgpt`, `openai-api`, ...), never the harness |
| `wi account remove PROVIDER/NAME` | Remove an account no profile names, with the secrets stored through it |
| `wi account login PROVIDER/NAME --place PLACEMENT [--driver DRIVER] [--secret NAME \| --config-dir DIR \| --native \| --login \| --login-file FILE]` | Set how the account is proven on a placement profile, for one harness (`--driver`) when several use the account, as Codex and Pi a `chatgpt` one; without an option, read a token (a Claude setup-token, an API key) on standard input; `--login` runs the agent's sign-in once for the placement (Pi's ChatGPT device code) and keeps the login for its agents |
| `wi account logout PROVIDER/NAME --place PLACEMENT [--driver DRIVER]` | Remove the account's credential on a placement profile, for one harness when it has several there |

Settings → Accounts in `wi web` signs harnesses in from the browser (Claude's login or long-lived token, Codex, Pi), running the sign-in on wi's host. An agent profile names its account with `wi agent profile put NAME --driver claude --account claude/second`, or `--driver pi --account chatgpt/work`; a Codex profile may name the same `chatgpt/work`. See [Accounts](../../concepts/agents/#accounts).

## Repositories

Single-repository commands default to the current item's registered repository when the selector is omitted. Explicit names or IDs override context. Outside an item, pass a selector. `rename NEW` renames the current repository; `upstream URL` configures its upstream. `list` remains global and `add` still requires a new name.

| Command | Purpose |
| --- | --- |
| `wi repo add NAME --from SOURCE [--branch BRANCH] [--local] [--upstream URL] [--upstream-branch BRANCH]` | Import an independent store, inferring integration upstream from a URL or local origin; `--local` disables inference |
| `wi repo list [--all]` | List names, integration branches, state, and upstream destinations; `--all` includes archived repositories |
| `wi repo show [NAME]` | Read registry metadata, live Git tracking, store path, and integration commit |
| `wi repo rename [OLD] NEW` | Change a unique name without moving resources |
| `wi repo settings show [NAME] [--json] [--show-sensitive]` | Inspect stored repository overrides and effective plugin settings |
| `wi repo settings set [NAME] plugins.PLUGIN.OPTION VALUE` | Set a registered repository-scoped option through the daemon |
| `wi repo settings unset [NAME] plugins.PLUGIN.OPTION` | Remove an override and restore global/default inheritance |
| `wi repo files list\|add\|cat\|remove [NAME] [PATH]` | Manage untracked files, such as a `.env`, that Wi copies into each checkout |
| `wi env [list\|show\|set\|unset] [--env NAME \| --place PROFILE] [--repo REPO] [KEY=VALUE...\|KEY]` | Manage the environments set for the processes Wi starts for items: a repository's default, a named one, or a placement profile's |
| `wi env set KEY --secret NAME` | Make a variable refer to a stored secret, whose value only the processes Wi starts get |
| `wi env create\|edit\|remove NAME [--description TEXT]` | Manage a repository's named environments, given to items with `wi new --env` or `wi edit --env` |
| `wi repo upstream [NAME] URL [--branch BRANCH]` | Edit origin and integration branch tracking in Git; `--clear` removes tracking but keeps origin |
| `wi repo status [NAME] [--fetch]` | Inspect cached ahead/behind history, optionally fetching without integrating |
| `wi repo sync [NAME]` | Fetch and fast-forward integration, refusing divergence; defaults to the current item’s repository |
| `wi repo sync [NAME] --merge` | Reconcile divergent histories in a dedicated checkout; finish with `--continue` or `--abort` |
| `wi repo sync [NAME] --reset-to-upstream --yes` | Replace integration with upstream, checking exact tips and retaining a recovery ref |
| `wi repo archive [NAME]` | Hide a repository and block new items, preserving all Git data and existing work |
| `wi repo restore [NAME]` | Make an archived repository available for new items again |

## List JSON

`wi list --json` prints an `ItemService.ListItems` response object, not a top-level array. The `items` array contains rows with full `id`, `slug`, `title`, `state`, `labels`, `repository_id`, `owner`, `created_at`, `updated_at`, `blockers`, ranking settings and `observation`. The default attention sort adds `attention_group` and `section` to each row. Fields at their default value are omitted.

Use `--repo NAME_OR_ID` to restrict the list to a registered repository. Delegated items are hidden by default. `--include-delegations` adds every matching delegation the caller can view. Use `--delegated-by ITEM` instead to see only that item's direct delegations. `--label '!'` clears inherited label rules so a following `--label worker` requires the exact label `worker` without applying config or environment defaults.

The default `--sort attention` groups text output by actionability. `--sort created` lists the oldest items first, `created-desc` lists the newest first, and `updated` puts the most recently updated first. These sorts produce a single table in the same order as the JSON rows. Items with equal timestamps sort by ID.

Without a limit, the CLI returns all matching items, including all matching closed items with `--closed` or `--all`. Set `--limit N` to request a page of up to N items. If the response has a nonempty `next_page_token`, pass it as `--page-token` with the same filters and sort. Stop when the field is absent. Tokens are offsets, not snapshots: if items change while you page, a row may be skipped or repeated.

```bash
# All listed items, using stable IDs instead of truncated text selectors.
wi list --json | jq -r '.items[] | [.id, .slug, .title] | @tsv'

# Items in the NEEDS ATTENTION group, in ranking order.
wi list --json | jq -r '.items[] | select(.attention_group == "ATTENTION_GROUP_NEEDS_ATTENTION") | .id'

# First page of the oldest backlog items in a repo with the exact worker label.
wi list --repo api --state backlog --include-delegations --label '!' --label worker --sort created --limit 10 --json
```

Use a JSON parser rather than matching serialized whitespace. An active item can be in any of the needs-attention, working or waiting groups without changing its lifecycle state.

## Durable items

| Command | Purpose |
| --- | --- |
| `wi new` | Create backlog work or create and delegate with `--start`; `--prompt` starts an agent with that message, without changing the description |
| `wi show` | Read metadata and the durable description, with the repository, its upstream, and how many commits the branch is ahead of and behind it (as of the last fetch), and the [tokens it used](../../concepts/token-usage/) |
| `wi search` | Find items by title, labels, description, or notes, closed ones included |
| `wi edit` | Edit title, description, labels, and deep work together; open an editor when no edit flags are supplied |
| `wi events` | Read append-only item history |
| `wi send ITEM [--wait] MESSAGE` | Say something to an item's agent, starting it when needed; `--wait` prints its answer |
| `wi auth rotate` | Replace the operator's and `wi web`'s credentials; the old ones stop working |
| `wi access [list\|grant\|revoke]` | Say what items' agents may do to other items |
| `wi note` / `wi notes` | Add to or read the item's log of short progress notes |
| `wi attach` / `wi attachments` / `wi attachment cat` | Attach a file to the item, list attachments, print one |
| `wi state show\|set` | Inspect or mutate lifecycle only |

`wi edit` defaults to the current item. Select another with `--item SELECTOR` or a positional selector; use IDs for closed items.

Same-repository items created by an agent default to that agent's item as upstream. Person-created items and cross-repository delegations default to integration. `wi new --no-upstream` explicitly chooses integration instead. `wi new --upstream ITEM|BRANCH` records where the item merges back and, without an explicit `--base`, starts it at that upstream's branch head. Before an upstream item has a branch, creation uses its immutable starting commit; start that item before merging into it. Item selectors take precedence; `branch:NAME` forces a branch and `item:SELECTOR` requires an item. `wi edit --upstream ITEM|BRANCH` changes it; `--no-upstream` clears it. Without a recorded upstream, the repository's integration branch is used. Ownership changes do not change this setting. Branches must exist in the owned store; item upstreams must belong to the same repository and cannot form cycles.

`wi show` labels the merge destination and the ref used for ahead/behind counts. For an integration-branch destination, its remote tracking ref is used when configured, without fetching.

```bash
wi edit --title "Clarified objective"
wi edit --desc-file task.md
wi edit --label backend --remove-label blocked
wi edit --deep
wi edit --no-deep
wi edit --item auth --title "Fix refresh" --label urgent
wi edit --item auth
```

With no edit flags, Wi opens a private title-and-description draft using `$VISUAL`, then `$EDITOR`, then `vi`. Keep the first line `Title: <text>`, a blank line, then the description. Editor commands may include arguments. A nonzero editor exit or invalid document changes nothing and retains the private draft for recovery.

Titles are non-empty single-line UTF-8, at most 512 bytes. Descriptions are UTF-8, at most 4 MiB; an empty file clears the description. Labels may be repeated but cannot be both added and removed in one edit. `--deep` and `--no-deep` are mutually exclusive.

All requested metadata changes are validated and committed together. Wi refuses stale item revisions or description digests instead of overwriting concurrent edits. Description bytes stay on disk, staged for durable recovery; the database contains only hashes. If native materialization fails after commit, Wi explicitly reports the retained edit and pending description rather than claiming rollback. Do not discard the staged file: reconcile the canonical description with either its expected old content or the committed staged content, then the daemon can finish recovery. Unrelated items remain usable.

Editing does not change lifecycle, slug, branch, checkout, conversation, or agent, and sends no prompt. Use `wi show` to read metadata and description. JSON prints the `UpdateItemResponse`: the updated `item`, with its new `revision`. The command sends the revision it read as `expected_revision`, so an edit made in between fails instead of being overwritten. No-op edits leave the item unchanged without adding an event.

### Notes and attachments

```bash
wi note "Dropped the cache approach: invalidation races with merge"
wi notes
wi attach REPORT.md
wi attach --as login-bug.png -m "Login fails after redirect" /tmp/shot.png
wi attachments
wi attachment cat REPORT.md
```

Notes are append-only, timestamped, and at most 2 KB. While the item has a worktree, each note records its `HEAD`. Attaching copies a file of at most 16 MB into the item and adds a note; attaching under an existing name replaces it, and earlier content stays readable with `wi attachment cat DIGEST`, using the digest its note recorded. A file attached from inside the item's checkout also records its path there: shelving, closing or releasing the checkout removes an untracked file that is unchanged since it was last attached from that path, and says so, because the item keeps its content. A file edited since, or any other uncommitted file, still blocks as before. Options go before the note text. Notes never mark an item unread, raise attention, or reach the agent. JSON output returns the full records.

### Search

```bash
wi search cache
wi search --state closed "session cache"
wi --json search otto deploy
```

Search finds items whose title, slug, labels, description, or notes contain every word of the query, ignoring case; a quoted phrase is one term, and attachment names count as notes. Results rank by the strongest field matched (title, labels, description, then notes), then by most recent update, and a description or notes match shows an excerpt around it. All states are searched unless `--state backlog|active|closed` narrows it; `--limit` caps the results (default 50). Search reads descriptions and notes from the item directories on each query, which stays fast at the size of a personal work list. Conversations are not searched yet.

The former title, label, and deep metadata commands have been removed; there are no aliases. Lifecycle and workflow verbs remain separate.

## Workspaces

| Command | Purpose |
| --- | --- |
| `wi workspace status` | Inspect checkout assignment and Git state |
| `wi workspace ensure` | Materialize or reclaim a checkout |
| `wi workspace setup` | Set the checkout up again: copy repository files and run the setup command |
| `wi workspace release [--destroy]` | Release the item's checkout claim when safe; `--destroy` commits uncommitted changes to the item's branch, then destroys the slot instead of keeping it warm |
| `wi workspace commit` | Commit the checkout's changes to the item's branch, or `--amend` its last commit |
| `wi placement profile list\|add\|put\|remove` | Manage placement profiles, which select where checkouts and agents run. `--pool-limit N` refuses a claim beyond N slots of the profile, claimed or warm; `--warm-limit N` (default 4, 0 for none) keeps at most N released slots warm per repository, destroying a slot released beyond it |
| `wi placement default [PROFILE] --repo NAME` | Read or set the placement profile of a repository's new items |
| `wi placement default [PROFILE] --installation` | Read or set the placement profile of new items in every repository without its own |
| `wi placement drivers [DRIVER]` | List slot drivers, or one driver's settings |
| `wi placement doctor PROFILE` | Check a profile in a throwaway slot |
| `wi placement collect [--profile NAME [--repo REPO]]` | Destroy orphan slots, keeping warm ones; with `--profile`, destroy that profile's warm slots (of one repository with `--repo`) instead |

See [Placements](../../concepts/workspaces/#placements).

## Agents

| Command | Purpose |
| --- | --- |
| `wi agent runtime status\|ensure\|stop\|restart` | Inspect, start (in a mode), stop, or restart the item's agent |
| `wi agent status` | Inspect the agent: online, mode, status, capabilities, generation, terminal and control |
| `wi agent monitor --content` | Follow live message text, reasoning, tool calls and activity |
| `wi agent settings [show]` | Show an item's model and reasoning level and the available models |
| `wi agent settings set [--restart] NAME=VALUE...` | Change them for the item, live where the running agent supports it |
| `wi agent profile list` | List agent profiles and the default |
| `wi agent profile add NAME --driver DRIVER [--label LABEL] [KEY=VALUE...]` | Add an agent profile; the driver validates its settings |
| `wi agent profile edit NAME [--label LABEL] [KEY=VALUE...]` | Change a profile's label or settings; `KEY=` removes one |
| `wi agent profile remove NAME` / `wi agent profile default NAME` | Remove a profile, or make one the default |
| `wi agent profile title-model [DRIVER [model=MODEL] [reasoning=LEVEL] \| --clear]` | Show or set the model that writes item titles, whatever agent an item uses; cleared, the default profile's model does |
| `wi agent profile set [--item <selector>] PROFILE [NAME=VALUE...]` | Move a stopped item to another profile: one of its conversation's driver, or any before it has a conversation; `NAME=VALUE` changes its model or reasoning in the same step |
| `wi agent control abort` | Abort the current agent run |
| `wi agent answer [ANSWER...]` | Show the question the agent waits on, or answer it: one answer per question, an option number or label, or your own text |

## Attention and views

| Command | Purpose |
| --- | --- |
| `wi list` | Project work by actionability and apply filters |
| `wi attention activity` | Show prompt, completion, and defer facts |
| `wi attention defer` | Move ready work behind other candidates |
| `wi attention queue` | Read the ranked attention queue |

## Interactive access

| Command | Purpose |
| --- | --- |
| `wi terminal status\|ensure\|enter\|close` | Low-level tmux access |
| `wi switch` | Pick or enter active work |
| `wi pick` | Choose an item and print its ID |
| `wi web` | Serve the browser client: work list, conversations, code and review |
| `wi next` | Select ready work and enter it |

## Workflow commands

| Command | Purpose |
| --- | --- |
| `wi start` | Activate backlog work; `--skip-setup` skips checkout setup; `--refresh` fast-forwards an unmodified branch to its current upstream |
| `wi resume` | Start an active item's agent |
| `wi wait` | Wait for a time, another item, or something external; `--then` sends the agent a message once the item no longer waits; `--clear` stops waiting |
| `wi blocker` | Add, list, or clear individual typed blockers with metadata and follow-ups, including usage blockers |
| `wi plugin` | List configured plugins or run one once |
| `wi move --place PROFILE` | Move an item to another placement with its branch, uncommitted changes and conversation; `--force` aborts a busy turn, and leaves a slot that cannot be reached |
| `wi shelve [--destroy]` | Clean up safely and return work to backlog; `--destroy` commits uncommitted changes, then destroys the slot |
| `wi close [--destroy]` | Clean up safely and retain history with a resolution; `--destroy` commits uncommitted changes, then destroys the slot |
| `wi reopen` | Return a closed item to work and start it; `--backlog` only returns it to the backlog |
| `wi delete` | Permanently remove cleaned closed task records |
| `wi shutdown` | Stop agents, terminals, and the daemon |
| `wi merge [--local] [--target BRANCH]` | Merge into the item's upstream, or the integration branch by default; `--target` overrides once. Only an integration-branch target synchronizes its remote upstream, unless `--local` is set. A closed upstream item is refused; set another with `wi edit --upstream` |

`wi close` retains the record and its resolution. For unfinished work closed by mistake, run `wi reopen <item-id>`; see [restoration](../../concepts/lifecycle/#composed-workflow-commands). File a new objective as a new item.

## Review and merge

| Command | Purpose |
| --- | --- |
| `wi review [status\|revisions]` | Show the item's captured revisions and review state |
| `wi review checkpoint` | Capture the checkout as a new revision now |
| `wi review diff [FROM] [TO] [--patch\|--stat] [--path PATH]` | Compare revisions or a revision with its base |
| `wi review comment --revision rN [-m TEXT] [--path PATH --line N]` / `wi review drafts` | Save draft comments, list them |
| `wi review publish --revision rN --drafts d1,d2 --verdict KIND [--summary TEXT]` | Publish drafts and a verdict as one round |
| `wi review approve\|request-changes\|withdraw-approval rN [-m TEXT]` | Record a verdict without comments |
| `wi review threads [--unresolved]` / `wi review thread tN` | Read the discussion |
| `wi review reply --revision rN --thread tN -m TEXT [--addressed]` | The author's reply to a thread |
| `wi review resolve\|reopen\|withdraw tN` | Change a thread's state |
| `wi review verdict rN` / `wi review notify qN` | Read a revision's verdicts; send a round's reminder again |
| `wi merge --request` / `--withdraw` | Ask the owner to merge the current work, or withdraw the request |
| `wi merge [--approved [--by REVIEWER]...] [--revision rN]` | Merge, optionally only an approved revision |

See [Review agent work](../../guides/review-and-follow-up/) and [Merge completed work](../../guides/merging/).

## Prompt templates

| Command | Purpose |
| --- | --- |
| `wi prompt list [--repo REPO]` | List effective templates, with repository names shadowing global names |
| `wi prompt show NAME [--repo REPO] [--expanded [--about ITEM | --item ITEM] [--var key=value]...]` | Print effective inputs and Markdown source, or preview the rendered body without creating anything; `--about` and `--item` provide `target.*` and `item.*` as `wi new --about` and `wi send` would |
| `wi prompt add\|edit NAME [--repo REPO] [--file PATH \| --stdin]` | Store Markdown, opening the editor if input is omitted; person-only |
| `wi prompt remove NAME [--repo REPO] [--force]` | Delete from the exact scope; refuses includers unless forced; person-only |

Use `--prompt-template NAME` and repeatable `--var key=value` on `new`, `start` and `send`. New also accepts `--about TARGET`. Start and send resolve `target.*` from the item's recorded `about`, including its recorded revision. Templates may declare required inputs and literal defaults, and include named templates. See [Prompt templates](../../guides/prompt-templates/) for frontmatter defaults and variables.

## Schedules

| Command | Purpose |
| --- | --- |
| `wi schedule [list]` | List schedules with their next and last runs |
| `wi schedule add --repo NAME (--cron EXPR \| --at TIME \| --in DURATION) (--prompt-template NAME \| --prompt TEXT \| --prompt-file PATH \| --stdin) [--var k=v]... [--max-open N] [--disabled]` | Start a new item from a named or inline template; settings belong in template frontmatter. Files and stdin are read once. `--max-open` and `--disabled` are optional |
| `wi schedule edit ID ... [--max-open N]` | Change a schedule's settings; unset flags keep their values |
| `wi schedule enable\|disable ID` | Turn a schedule's firings on or off |
| `wi schedule run ID` | Fire a schedule now without changing its next run |
| `wi schedule rm ID` | Remove a schedule; items it started are unaffected |

See [Schedule recurring work](../../guides/schedules/).

## Daemon and diagnostics

| Command | Purpose |
| --- | --- |
| `wi daemon start\|status\|doctor\|stop` | Diagnose or control the local daemon; `status` and `doctor` report a nearly full disk holding Wi's data or slot drivers' storage |
| `wi info [data-root\|socket\|operator-credential\|caller]` | Print the daemon's information, or one value |
| `wi version` | Print build identity |

## Global JSON output

`--json` may appear before or after the command:

```bash
wi --json list
wi list --json
```

JSON output is the API's: the response message of the call the command makes, printed as protobuf JSON with proto field names (`next_page_token`, not `nextPageToken`), enum values by name, and RFC 3339 timestamps. Its shape is defined by the [protos](../api/) rather than by each command. A command that waits for a job prints the response with the finished job, after re-reading the state it changed. Terminal-entering commands do not attach in JSON mode.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Error, including a refused operation (`FAILED_PRECONDITION`) or a stale read (`ABORTED`) |
| 2 | Usage error or invalid request (`INVALID_ARGUMENT`) |
| 3 | Not found (`NOT_FOUND`), or an unknown configuration key |
| 4 | Ambiguous selector |

When an operation fails after a durable step, the command reports the retained item and steps on standard error before exiting.
