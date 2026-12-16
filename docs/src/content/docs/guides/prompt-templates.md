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
placement: reviewer
title: "Review {{target.slug}}"
inputs:
  focus:
    description: What to review first
    default: correctness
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

The CLI sends the template reference and variables to the daemon, which renders it. For new work, the body becomes the description and, with `--start`, the first message. A template does not imply `--start`. Explicit `--title`, `--agent`, `--model`, `--reasoning` and `--place` override frontmatter. `placement` names the placement profile new items are created with; the creator needs access to it, as with `--place`. `environment` names the repository environment they are given, unless `--env` names one; the creator needs write on it, as with `--env`, and the placement must be isolated enough for it. Explicit `--label` values replace template labels; configured and environment default labels remain additive unless `--no-default-labels` is set. Without an explicit or template title, the daemon generates one. Start and send only use the rendered body; template settings do not change an existing item.

`--about TARGET` selects the target's repository and the outstanding merge request's revision, otherwise its latest captured revision. A target without either is refused; capture a revision with `wi review checkpoint --item TARGET` or request a merge first. The starting commit and all revision variables use that same selection. The new item records the target and selected revision as immutable creation context. `wi show` displays them; `wi show --json` exposes `item.about.item_id` and `item.about.revision`. Older creation records may have an empty revision from the former head fallback. Older items and ordinary items have no `about` record. Frontmatter `access` may grant the new item `view` or `message` on the target only if the creator can grant that level. `upstream: none` uses the repository integration branch; `default` uses the normal upstream. Explicit upstream flags win.

API clients can list open items about a target with `ListItemsRequest.about_item_id`. This includes delegations, but only items the caller may view. Set `states` explicitly to include closed items. Ownership and upstream are independent of `about`.

## Declared inputs

Declare caller inputs under `inputs:` in frontmatter. Each entry accepts a `description` and an optional string `default`. An input without a default is required, even if the body does not use it. Quote numeric defaults, such as `default: "42"`. Defaults are literal strings and cannot contain placeholders.

`--var` supplies or overrides an input. A template with `inputs:` rejects undeclared caller variables and undeclared free placeholders. A template without `inputs:` keeps accepting free variables as inputs and warns about unused `--var` values. Input names use the same key grammar as caller variables; built-in names and the `item.` and `target.` namespaces are reserved.

`wi prompt show NAME` prints effective inputs before the source, including their descriptions, required/default status and declaring template. API `PromptTemplate.inputs` reports the same information. Schedules must satisfy these inputs when saved. Editing a template warns if an affected schedule no longer satisfies them; its next firing fails until corrected.

## Includes

Use a literal name in the body to include a named template:

```markdown
---
inputs:
  focus:
    default: correctness
---
Review this change.
{{include "review-method"}}
```

Includes use the including template's scope. A repository template looks in its repository first, then globally. A global template includes only global templates, even when rendered for a repository. Inline schedule templates resolve like repository templates.

Included frontmatter does not supply titles, settings or defaults. Its declared inputs become required inputs of the wrapper unless the wrapper supplies its own defaults. Variables and included bodies are substituted once; a variable value containing `{{...}}` stays literal. The render record lists every source used, root first.

Saving refuses missing includes, cycles, and more than three nested includes. Updating a template also checks its existing includers. Deleting an included template is refused and names the includers. `wi prompt remove NAME --force` bypasses that refusal; affected templates then fail to render until repaired.

Preview without creating or starting anything:

```bash
wi prompt show review --repo workitem --expanded --var focus=security
```

The API equivalent is `RenderPromptTemplate`, with the template selection, repository and variables. Its response includes the expanded body, render record and warnings.

## Variables

Use `{{name}}` in the body or frontmatter. Substitution happens once, so placeholders inside substituted values stay literal. Unknown variables fail rendering. Repeat `--var key=value` for custom variables; values may contain `=`. Keys contain only letters, digits and underscores. Dots are reserved for the built-in `item.` and `target.` namespaces. Invalid placeholder keys fail when a template is saved; invalid `--var` keys fail before rendering.

Only built-in variables may appear in `access`, `labels`, `agent`, `model`, `reasoning`, `upstream`, `placement` and `environment`. Rendering refuses caller variables in these fields, naming the field and variable. The title, description and body accept caller variables.

Common variables are `repo`, `date`, `time`, `datetime` and `weekday`. Start and send provide item facts under `item.`, and new with `--about` provides them under `target.`. Start and send also provide `target.*` from the item's recorded `about` target and revision. They do not silently switch to a newer target revision. Without `about`, `target.*` remains unknown. The caller must be able to view the target.

Available item and target facts:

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
