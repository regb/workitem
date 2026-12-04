---
title: Prompt templates
description: Reuse daemon-owned prompts for new work, messages and schedules.
---

Templates are Markdown with optional YAML frontmatter. They live in the daemon, not in Git. People manage them; agents may list and use them.

```bash
wi prompt add review --file review.md
wi prompt list
wi prompt show review
wi prompt edit review
wi prompt remove review
```

Without `--file` or `--stdin`, add and edit open `VISUAL`, then `EDITOR`, then `vi`. Failed drafts remain available for recovery. Add `--repo NAME` to manage a repository template. A repository template shadows a global template with the same name. Show and list include the global fallback; edit and remove only change the exact scope you selected.

For example, `review.md` might contain:

```markdown
---
description: Diff-only review
agent: pi
model: openai/gpt-6.2-sol
reasoning: high
labels: [review-worker]
access: message
upstream: none
title: "Review {{target.slug}}"
---
Review {{target.id}} revision {{target.revision}}. Focus on {{focus}}.
Read the diff {{target.revision_base}}..{{target.revision_commit}}.
Read rules from {{target.upstream_head}}:REVIEW.md.
```

```bash
wi prompt add review --repo workitem --file review.md
wi new --about parser-fix --prompt-template review --var focus=correctness --start
wi start parser-fix --prompt-template continue --var focus=tests
wi send parser-fix --prompt-template follow-up --var focus=errors
```

The CLI sends the template reference and variables to the daemon, which renders it. For new work, the body becomes the description and, with `--start`, the first message. A template does not imply `--start`. Explicit `--title`, `--agent`, `--model` and `--reasoning` override frontmatter. Explicit `--label` values replace template labels; configured and environment default labels remain additive unless `--no-default-labels` is set. Without an explicit or template title, the daemon generates one. Start and send only use the rendered body; template settings do not change an existing item.

`--about TARGET` selects the target's repository and the outstanding merge request's revision, otherwise its latest captured revision. A target without either is refused; capture a revision with `wi review checkpoint --item TARGET` or request a merge first. The starting commit and all revision variables use that same selection. The new item records the target and selected revision as immutable creation context. `wi show` displays them; `wi show --json` exposes `item.about.item_id` and `item.about.revision`. Older creation records may have an empty revision from the former head fallback. Older items and ordinary items have no `about` record. Frontmatter `access` may grant the new item `view` or `message` on the target only if the creator can grant that level. `upstream: none` uses the repository integration branch; `default` uses the normal upstream. Explicit upstream flags win.

API clients can list open items about a target with `ListItemsRequest.about_item_id`. This includes delegations, but only items the caller may view. Set `states` explicitly to include closed items. Ownership and upstream are independent of `about`.

## Variables

Use `{{name}}` in the body or frontmatter. Substitution happens once, so placeholders inside substituted values stay literal. Unknown variables fail rendering. Repeat `--var key=value` for custom variables; values may contain `=`. Keys contain only letters, digits and underscores. Dots are reserved for the built-in `item.` and `target.` namespaces. Invalid placeholder keys fail when a template is saved; invalid `--var` keys fail before rendering.

Only built-in variables may appear in `access`, `labels`, `agent`, `model`, `reasoning` and `upstream`. Rendering refuses caller variables in these fields, naming the field and variable. The title, description and body accept caller variables.

Common variables are `repo`, `date`, `time`, `datetime` and `weekday`. Start and send provide item facts under `item.`, and new with `--about` provides them under `target.`:

- `id`, `slug`, `title`, `branch`, `head`
- `created_from`, the immutable starting commit
- `merge_base`, the current branch tip's merge base with the item's upstream. Both `head` and `merge_base` follow the branch tip, not a captured revision.
- `upstream_head`, the current upstream tip, suitable for trusted rule files
- `revision`, the outstanding merge request's revision or the latest captured revision. On creation this is the revision recorded in `about`.
- `revision_commit`, that revision's captured commit, including captured uncommitted work
- `revision_base`, that revision's recorded base commit, not a merge base recomputed during rendering

Rendering fails if a requested revision fact is unavailable. API clients can fix a revision with `about_revision_id` on creation and rendering requests.

## Render records

Rendering returns `render_record`, containing a root-first `sources` list and the SHA-256 of the rendered body. Each source identifies its name, repository scope, revision and content hash. An inline root is explicitly marked inline. No past template versions are retained.

Creation stores this record on the item, exposed as `item.render_record` in JSON. `wi show` displays the source names and revisions. The body hash can be compared with the current description to detect later edits. Start and send return the record in their API responses without storing it per message. A render record documents provenance; it does not grant authority.

A new template conflicts with raw `--prompt` and `--desc-file`; start conflicts with raw `--prompt` and `--send-nothing`; send conflicts with positional message text, `--file` and `--stdin`.

Schedules use the same named templates or keep one inline template. See [Schedule recurring work](../schedules/).
