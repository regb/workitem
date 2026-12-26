package cli

import (
	"fmt"
	"io"
	"strings"
)

type helpOption struct {
	Flag string
	Text string
}

type helpDoc struct {
	Summary     string
	Usage       []string
	Description []string
	Options     []helpOption
	Environment []helpOption
	Examples    []string
	SeeAlso     []string
}

var helpDocs = map[string]helpDoc{
	"repo": {
		Summary:     "Manage named Wi-owned repositories",
		Usage:       []string{"wi repo <add|list|show|rename|archive|restore|upstream|status|sync|settings|files|env>"},
		Description: []string{"Single-repository commands default to the current item's registered repository when NAME is omitted; explicit names or IDs override context. Rename accepts only NEW for the current repository. Outside an item, pass a selector. List remains global and add requires a new name. Repository names are unique human-facing selectors. Stable repository IDs determine Git store paths and item references. Registering a repository authorizes project-local agent resources in its verified managed worktrees. Pi receives per-launch approval, and a worktree .envrc is loaded unless plugins.direnv.load is false."},
		SeeAlso:     []string{"repo list", "repo rename", "repo archive", "repo restore", "repo settings", "repo files", "env"},
	},
	"prompt": {
		Summary:     "Manage daemon-owned Markdown prompt templates",
		Usage:       []string{"wi prompt list [--repo REPO]", "wi prompt show NAME [--repo REPO] [--expanded [--about ITEM | --item ITEM] [--var KEY=VALUE]...]", "wi prompt <add|edit> NAME [--repo REPO] [--file PATH | --stdin]", "wi prompt remove NAME [--repo REPO] [--force]"},
		Description: []string{"Templates have optional YAML frontmatter. Repository templates shadow global templates of the same name. Only people may change templates; agents may list and use them. add/edit opens VISUAL or EDITOR when no input is supplied. edit/remove address the exact scope, never a global fallback."},
	},
	"secret": {
		Summary: "Keep tokens for environments and accounts",
		Usage:   []string{"wi secret set NAME", "wi secret list", "wi secret delete NAME"},
		Description: []string{
			"Secrets are values the daemon keeps for the processes it starts, such as a GitHub token. An environment variable refers to one with wi env set KEY --secret NAME, in a repository's default environment, a named one (--env) or a placement profile's (--place), and the processes wi starts for the items it applies to get its value in KEY. The value is read when the process starts.",
			"An agent's login belongs in its account, not in a placement profile: wi account login stores a Claude setup-token (claude setup-token, valid about a year and never refreshed, so one host's use does not log another out) as a secret of the account's own and gives it to the agents whose profile names the account. wi daemon doctor notes a placement environment that maps a driver's login variable, such as CLAUDE_CODE_OAUTH_TOKEN, to a secret.",
			"set reads the value on standard input, never from the command line: from a terminal, one line without echo; otherwise all of it, one trailing line end dropped. It replaces any value the secret had and records when it was set. list names the secrets and when they were set, never their values, and warns of those set more than about eleven months ago. delete removes one; agents whose placement names it then fail to start, with FAILED_PRECONDITION naming it, until it is set again.",
			"Names are 1 to 64 lowercase letters, digits, '-' or '_', starting with a letter or digit. Values are kept on the daemon's host, as private files under the data root: not in the database, its events, a profile, a claim, a tmux session or a response. Every secret command is the installation admin's. An agent can read its own placement's secret, which is in its environment: use one token per placement, one per host, so that a compromised one is revoked alone.",
		},
		Examples: []string{"wi secret set gh-bot  # then paste the token", "wi env set GH_TOKEN --secret gh-bot --place box", "wi env set GH_TOKEN --secret gh-bot --env deploy", "claude setup-token  # an agent's login goes to its account:", "wi account login claude/box --place box", "wi secret list"},
		SeeAlso:  []string{"env", "placement", "account"},
	},
	"account": {
		Summary: "Keep the provider accounts that pay for agents",
		Usage: []string{
			"wi account [list]",
			"wi account add PROVIDER/NAME [--label LABEL]",
			"wi account remove PROVIDER/NAME",
			"wi account login PROVIDER/NAME --place PLACEMENT [--driver DRIVER] [--secret NAME | --config-dir DIR | --native | --login | --login-file FILE]",
			"wi account logout PROVIDER/NAME --place PLACEMENT [--driver DRIVER]",
			"wi account usage [PROVIDER/NAME] [--refresh]",
		},
		Description: []string{
			"An account is what pays for agents: a subscription, such as claude/main or chatgpt/me, or an API key, such as openai-api/work. Its provider names who bills, never the harness: claude (Claude Code), chatgpt (Codex and Pi), openai-api (Codex and Pi), anthropic-api, gemini, openrouter, xai, groq, mistral, deepseek (Pi), antigravity. Codex and Pi on one ChatGPT plan use one chatgpt account and share its quota. An agent profile names the account it uses, and its driver is the harness (wi agent profile put NAME --driver codex --account chatgpt/me); a profile without one uses whatever login its agent finds.",
			"When several harnesses use an account, each signs in on its own: --driver names the harness a credential is for (Codex and Pi cannot share one ChatGPT login, since a refresh rotates the refresh token). An API key needs none, any harness taking it, and --login infers the harness whose sign-in it runs. logout takes --driver when the placement has credentials for several.",
			"An account's credentials say how it is proven on each placement profile, so profiles do not multiply by placements. login with nothing else reads a token on standard input (a Claude setup-token, from claude setup-token): from a terminal, one line without echo. It is stored as a secret of the account's own and given to the agent in CLAUDE_CODE_OAUTH_TOKEN. On a placement without isolation, such as local, the agent also gets a Claude configuration directory of the account's own, kept by wi, so it never uses ~/.claude. --secret binds a secret already stored with wi secret set. --config-dir gives a host directory you logged in with (CLAUDE_CONFIG_DIR=DIR claude, then /login), for placements without isolation. --native uses the login the agent finds where it runs: on the host, your own. For Codex, a chatgpt account's credential is a Codex home signed in to ChatGPT, --native or --config-dir (CODEX_HOME=DIR codex login), on host placements; an openai-api account's token is an OpenAI API key, given to Codex in CODEX_API_KEY. For Pi, the token is the provider's API key, given in its variable (OPENAI_API_KEY, ANTHROPIC_API_KEY, ...), and on a placement without isolation Pi gets an agent directory of the account's own, so it never uses ~/.pi/agent.",
			"--login keeps a login directory for the account on the placement, which every agent of the placement shares: Pi's auth.json, whose lock orders their refreshes, so one sign-in serves every slot. It runs the agent's own sign-in once on this machine (for chatgpt, pi auth login openai-codex --no-browser, a device-code sign-in) in a private temporary directory and sends the login to the daemon; --login-file FILE sends a login file an agent already wrote (for antigravity, agy's antigravity-oauth-token, written in a container: agy keeps a macOS sign-in in the keyring). A container slot mounts its item's account's login when it is made, and a sandbox is granted it: a slot made before, or for another account, cannot reach it; release the item's workspace and start it again. Antigravity logins are for placements that enclose their agents, each slot getting a copy.",
			"Starting an agent whose account has no credential on the item's placement, or whose token is not set, fails with FAILED_PRECONDITION naming the wi account login command to run. A usage limit blocks only the item that hit it, and it waits on its account's quota. usage shows each account's remaining quota, checked by the daemon on its host with a native or --config-dir credential the account has on a host placement, which serves the whole account since its credentials share its quota (wi usage shows your own logins); an antigravity login is read from the file wi keeps. A setup-token lets Claude run agents but not read the plan's usage: an account with no other credential says that its limits are known only from its agents' limit notices.",
			"Every account command is a person's; changes are the installation admin's. No command or response shows a token. remove refuses an account a profile names, and removes the secrets stored through it, as logout removes one.",
		},
		Options:  []helpOption{{"--place PLACEMENT", "The placement profile the credential is for, such as local or box."}, {"--driver DRIVER", "With login or logout: the harness the credential is for, when several use the account."}, {"--secret NAME", "With login: bind a stored secret."}, {"--config-dir DIR", "With login: a host configuration directory."}, {"--native", "With login: the agent's own login where it runs."}, {"--login", "With login: sign in once for the placement and keep the login for its agents."}, {"--login-file FILE", "With login: keep a login file the agent wrote."}, {"--label LABEL", "With add: the name shown for the account."}, {"--refresh", "With usage: ask the providers again."}},
		Examples: []string{"wi account add claude/second", "claude setup-token  # then paste the token:", "wi account login claude/second --place box", "wi account login claude/second --place local --secret claude-second", "wi account login claude/main --place local --native", "wi account add chatgpt/work", "wi account login chatgpt/work --place box --login", "wi agent profile put pi-work --driver pi --account chatgpt/work", "wi account login chatgpt/work --place local --driver codex --native", "wi agent profile put codex-work --driver codex --account chatgpt/work", "wi account add openai-api/api", "wi account login openai-api/api --place box  # then paste the API key", "wi agent profile put claude-second --driver claude --account claude/second", "wi account usage"},
		SeeAlso:  []string{"secret", "agent profile", "placement"},
	},
	"usage": {
		Summary: "Show subscriptions' quotas, and the tokens and cost of items",
		Usage: []string{
			"wi usage [show] [--refresh]",
			"wi usage item [--by DIMENSION[,...]] [--tree] [--time-zone ZONE] [--item <selector>] [item]",
			"wi usage stats [--by DIMENSION[,...]] [--since WHEN] [--until WHEN] [--repo REPO] [--item ITEM]... [--include-delegations] [--state STATE] [--account ACCOUNT] [--provider NAME] [--harness NAME] [--model NAME] [--profile NAME] [--place NAME] [--sort keys|amount|tokens] [--top N] [--time-zone ZONE]",
			"wi usage prices [list]",
			"wi usage rebuild [--item <selector>]... [item]...",
		},
		Description: []string{
			"Without a command, or with show, the usage plugin shows how much of each subscription's quota is left; wi account usage shows it per account. The other commands are about tokens: what the models used for each item, as its harness recorded it per request.",
			"item breaks down one item's usage, with a line for what its agent delegated; --tree lists the delegations. stats adds up the usage of the installation, or for an item's agent that of its item and its delegations. --by takes day, week, month, repository, item, harness, provider, account, profile, placement, model or kind, several separated by commas. Only the installation admin sees accounts; others see the provider, who bills.",
			"Input is what was sent and not read from a cache; cache reads and writes are apart, and reasoning is part of output. Amounts are the tokens at API prices: the cost, for an account that is an API key, and otherwise an estimate marked ≈ of what a subscription's use would have cost by the token. Tokens of a model without a price are counted as unpriced, never as free.",
			"prices lists the prices, where they come from and when they were last synced: the daemon reads them from models.dev when it starts and daily, and uses those its build carries until it could. A price that changed applies from when wi saw the change. rebuild counts conversations again from their files, each request at the price known for its time: run it once to count those from before wi counted usage.",
			"Counts can be partial, and the notes say how: Claude's compaction requests leave no counts, and some versions of a harness record less. See the token usage page of the documentation.",
		},
		Options:  []helpOption{{"--by DIMENSION", "What to group by; model for item, day for stats."}, {"--tree", "With item: list the delegated items."}, {"--since WHEN", "With stats: 30d (the default), 4w, 12h, a date, or all."}, {"--until WHEN", "With stats: the end, excluded, in the same forms."}, {"--include-delegations", "With stats and --item: add what the items delegated."}, {"--top N", "With stats: the N largest rows."}, {"--sort ORDER", "With stats: keys, amount or tokens."}, {"--time-zone ZONE", "The zone of days, weeks and months; the daemon's by default."}, {"--refresh", "With show: ask the providers again."}},
		Examples: []string{"wi usage", "wi usage item auth --tree", "wi usage stats --by week --since 12w", "wi usage stats --by item --top 10", "wi usage stats --by day,model --since 7d --repo wi", "wi usage prices", "wi usage rebuild"},
		SeeAlso:  []string{"account", "show"},
	},
	"schedule": {
		Summary: "Start new items on a cron schedule, or once",
		Usage: []string{
			"wi schedule [list]",
			"wi schedule add --repo NAME (--cron EXPR | --at TIME | --in DURATION) (--prompt-template NAME | --prompt TEXT | --prompt-file PATH | --stdin) [--var KEY=VALUE]... [--max-open N] [--disabled]",
			"wi schedule edit ID [--repo NAME] [--cron EXPR | --at TIME | --in DURATION] [--time-zone ZONE] [--prompt-template NAME | --prompt TEXT | --prompt-file PATH | --stdin] [--var KEY=VALUE]... [--max-open N]",
			"wi schedule <enable|disable|run|rm> ID",
		},
		Description: []string{
			"A schedule starts a new item in a repository on a cron schedule, as if its prompt had been sent from the dashboard: the item is created and its agent started with the prompt. Each firing creates a new item, even while an earlier one is open.",
			"A one-off runs once instead, handy for a reminder: --at a time (2026-12-01 09:00, or 09:00 for the next one to come, read in --time-zone or the local zone, or RFC 3339), or --in a duration (30m, 2h, 1d). It is disabled once it fired and kept with its run; edit it with a new --at or --in to run it again, or --cron to make it repeat.",
			"The prompt is stored in the schedule. --prompt-file and --stdin are read once, when add or edit runs; the file is not kept or read again, so changing it later has no effect. To change the prompt, run edit with the new text.",
			"--cron takes five fields (minute hour day-of-month month day-of-week) or a descriptor such as @daily, read in --time-zone, an IANA name such as Europe/Paris; without one, in the daemon's local time zone (with edit, an empty value returns to it). Without --title, the item's title is generated from the prompt. Title and prompt may use {{date}}, {{time}}, {{datetime}}, {{weekday}} and {{repo}}.",
			"--model and --reasoning set each run's model and reasoning level, as wi new does; without them, runs use the profile's. With edit, an empty value returns a setting to the profile's.",
			"--max-open N keeps runs from stacking up: a firing is skipped while N items this schedule started are still open (backlog or active), and the schedule shows why under Last. --max-open 1 skips while the previous run is open; 0 removes the limit. Running a schedule by hand with run ignores it.",
			"The daemon fires a schedule at its next run time; a firing up to five minutes late still runs, and one missed by longer is skipped, except a one-off's, which runs late rather than never. run fires a schedule now without changing its next run. IDs may be abbreviated to a unique prefix.",
		},
		Examples: []string{`wi schedule add --repo workitem --cron "0 9 * * 1-5" --prompt-template triage`, `wi schedule add --repo workitem --in 2h --prompt "Remind me to check the deploy"`, `wi schedule disable 01M7`, `wi schedule run 01M7`},
	},
	"env": {
		Summary: "Manage the environments that set the variables of items' processes",
		Usage: []string{
			"wi env [list] [--repo REPO]",
			"wi env show [--env NAME | --place PROFILE] [--repo REPO] [--show-values]",
			"wi env set [--env NAME | --place PROFILE] [--repo REPO] KEY=VALUE...",
			"wi env set [--env NAME | --place PROFILE] [--repo REPO] KEY --secret SECRET",
			"wi env unset [--env NAME | --place PROFILE] [--repo REPO] KEY...",
			"wi env create|edit NAME [--repo REPO] [--description TEXT]",
			"wi env remove NAME [--repo REPO]",
		},
		Description: []string{
			"An environment is a set of variables wi sets for the processes it starts for an item: its agent runtime (TUI and headless), setup commands, wi run commands and terminals. There are three, from least to most specific: the environment of the item's placement profile (--place), the repository's default environment (without --env), which every item of the repository gets, and the named environment the item was given (--env), if any. A more specific one wins for each variable, values and secrets alike; the agent's account applies last. They apply over the daemon's environment and plugin hooks, such as direnv's .envrc, which may build on them but do not replace them. Changes apply to processes started afterwards; a running agent keeps the environment it started with. Wi never writes a .env file: a project that needs one can write it in its setup command.",
			"A named environment belongs to a repository and is given to an item when it is created (wi new --env NAME, or a template's environment: frontmatter), or later with wi edit --env NAME or --no-env while its agent is stopped and it holds no container slot (shelve it first). wi show names it and who chose it, and each agent start records it, with its revision and the names of its secrets, never their values. Giving an environment to an item is a person's, or an agent's granted write on it (wi access grant --on-env NAME); another item's agent needs that grant as well to work in or drive an item that holds one, its own item aside. remove refuses an environment an open item holds, and deletes the access granted on it.",
			"An environment works on any placement, with secrets or without. An agent that runs as your own user, as on the local placement, can read the secrets wi stores, whatever environment it was given: an environment says what an agent is handed, and isolation what it can reach.",
			"Values may be sensitive: show, set and unset print the variables with their values hidden unless --show-values is given, and history records which keys changed, never values. With --secret, a variable refers to a secret the daemon stores (wi secret set SECRET): only its name is kept, show prints KEY -> secret SECRET, and the value goes only into the started process's environment, never into the item's tmux session, a command line, a response or wi web. A start whose secret is not set fails, naming it. WI_* names, TMUX and TMUX_PANE are reserved. A placement profile's environment is pinned on each claim when it is made. Settings → Environment variables in wi web edits the repository's default and named environments. Changing environments is the installation admin's.",
		},
		Options: []helpOption{
			{"--repo REPO", "The repository; defaults to the current item's."},
			{"--env NAME", "A named environment of the repository, instead of its default."},
			{"--place PROFILE", "A placement profile's environment, instead of a repository's."},
			{"--show-values", "Print values with show, set and unset."},
			{"--secret SECRET", "With set and one KEY, refer to a stored secret instead of a value."},
			{"--description TEXT", "With create or edit, what the environment is for."},
		},
		Examples: []string{"wi env set DATABASE_URL=postgres://localhost/app PORT=8080", "wi env create deploy --description \"production deploys\"", "wi env set --env deploy FLY_API_TOKEN --secret fly-deploy", "wi new --title \"Ship 1.4\" --env deploy --place box", "wi env set --place box GH_CONFIG_DIR=/home/wi/.config/gh", "wi env list", "wi env show --env deploy"},
		SeeAlso:  []string{"secret", "new", "edit", "access", "placement", "repo files"},
	},
	"repo files": {
		Summary: "Manage files wi copies into each checkout",
		Usage:   []string{"wi repo files list [NAME]", "wi repo files add [NAME] PATH [--from FILE|-]", "wi repo files cat [NAME] PATH", "wi repo files remove [NAME] PATH"},
		Description: []string{
			"Repository files are untracked files a checkout needs, such as a .env, kept by wi instead of Git. Each is stored at the path it takes in a checkout, and copied there on every new claim, before the setup command runs. wi lists them in the owned store's info/exclude, so Git ignores them in every worktree. A file the branch tracks at the same path wins: the copy is skipped with a warning. plugins.files.skip lists files not copied; setup still reads every file from $WI_FILES.",
			"add reads PATH from the current directory unless --from names another file, or - for standard input, and replaces a stored file. remove deletes the stored file: checkouts that no item claims lose their unedited copy at once, claimed ones at their next claim, and Git keeps ignoring a copy until it is gone. A copy edited since it was placed is left, with a warning. Content is private: list shows paths and sizes, and only cat prints content. These commands are operator-only.",
		},
		Options:  []helpOption{{"--from FILE|-", "Read the content from FILE or standard input instead of PATH."}},
		Examples: []string{"wi repo files add .env", "wi repo files add biskoui certs/dev.pem --from ~/certs/biskoui.pem", "wi repo files list"},
		SeeAlso:  []string{"workspace setup", "repo settings"},
	},
	"repo settings":       {Summary: "Manage operator-owned repository settings", Usage: []string{"wi repo settings show [NAME] [--show-sensitive]", "wi repo settings set [NAME] plugins.PLUGIN.OPTION VALUE", "wi repo settings unset [NAME] plugins.PLUGIN.OPTION"}, Description: []string{"Repository names or IDs select stable daemon-owned settings. Omitted selectors use the current item repository. The daemon validates registered options and repository-scope permissions, fences concurrent changes by revision, and records compact change facts without setting values. These endpoints are operator-only. Rename and archive preserve settings. Changes apply to future operations, never reconfigure a running agent."}, SeeAlso: []string{"repo settings show", "repo settings set", "repo settings unset", "config plugins"}},
	"repo settings show":  {Summary: "Inspect stored overrides and effective plugin settings", Usage: []string{"wi repo settings show [NAME] [--show-sensitive]"}, Description: []string{"Includes stored overrides, effective plugin values, origins, revision, and warnings. JSON namespaces use plugins.NAME. Sensitive and unavailable values are hidden unless --show-sensitive is supplied. Does not execute plugin hooks or load a checkout."}, Options: []helpOption{{"--show-sensitive", "Reveal private stored/effective values; may expose secrets."}}, SeeAlso: []string{"repo settings"}},
	"repo settings set":   {Summary: "Set a registered repository option", Usage: []string{"wi repo settings set [NAME] plugins.PLUGIN.OPTION VALUE"}, Description: []string{"Strings are literal arguments, booleans are true/false, integers are decimal, and string arrays use JSON syntax. Global-only, unregistered, and invalid options are rejected by the daemon. Explicit false and empty values are overrides. Does not start an agent as part of the command itself."}, Examples: []string{"wi repo settings set biskoui plugins.direnv.load false", "wi repo settings set biskoui plugins.setup.trust always"}, SeeAlso: []string{"repo settings"}},
	"repo settings unset": {Summary: "Remove an override and restore inheritance", Usage: []string{"wi repo settings unset [NAME] plugins.PLUGIN.OPTION"}, Description: []string{"Removes the stored override and falls back to global user settings or plugin defaults. Also permits cleanup of preserved settings for unavailable plugins. Existing runtimes remain unchanged."}, SeeAlso: []string{"repo settings"}},
	"repo upstream": {
		Summary:     "Configure an optional remote integration upstream",
		Usage:       []string{"wi repo upstream [NAME] URL [--branch BRANCH]", "wi repo upstream [NAME] --clear"},
		Description: []string{"Atomically updates the owned Git store’s origin URL, remote-tracking fetch refspec, and integration branch tracking. Git is the source of truth. --clear removes branch tracking without deleting origin; no tracking means local-only operation. Branch defaults to the integration branch. No fetch, branch advancement, push, or original-checkout modification is performed. Finish or abort pending reconciliation before changing it."},
		Options:     []helpOption{{"--branch BRANCH", "Remote branch; defaults to the integration branch."}, {"--clear", "Make the integration branch local-only."}},
		SeeAlso:     []string{"repo status", "repo sync"},
	},
	"repo status": {
		Summary:     "Inspect integration and cached upstream history",
		Usage:       []string{"wi repo status [NAME] [--fetch]"},
		Description: []string{"Reports untracked, unfetched, equal, ahead, behind, or diverged history, local-only commits, fetch time, and pending reconciliation. Without --fetch, remote observations are cached and may be stale. --fetch refreshes the upstream but never advances the integration branch."},
		Options:     []helpOption{{"--fetch", "Refresh the upstream observation without integrating."}},
	},
	"repo sync": {
		Summary:     "Synchronize the owned integration branch without pushing",
		Usage:       []string{"wi repo sync [NAME]", "wi repo sync [NAME] --merge", "wi repo sync [NAME] --reset-to-upstream --yes", "wi repo sync [NAME] --continue", "wi repo sync [NAME] --abort"},
		Description: []string{"Defaults to the current work item’s registered repository when NAME is omitted. Outside a work item, pass NAME explicitly. Fetches the optional upstream and fast-forwards when behind; leaves an ahead branch alone and refuses divergence by default. --merge reconciles divergence in a dedicated detached checkout, preserving both histories. Resolve and stage conflicts there, then use --continue; --abort leaves integration unchanged and refuses to discard untracked files. --reset-to-upstream --yes replaces the integration tip with the fetched upstream after previewing and checking the exact tips, retaining the old tip under a recovery ref. Item branches and original checkouts remain unchanged. Active integrations, active Git operations, and checked-out integration branches are rejected. No automatic rebase or push is performed."},
		Options:     []helpOption{{"--merge", "Explicitly merge divergent histories in a reconciliation checkout."}, {"--reset-to-upstream", "Replace the local integration tip, retaining a recovery ref."}, {"--yes", "Confirm --reset-to-upstream."}, {"--continue", "Finish pending synchronization after native conflict resolution."}, {"--abort", "Abort pending reconciliation, preserving unrelated files."}},
	},
	"repo add": {
		Summary:     "Import an independent owned Git store",
		Usage:       []string{"wi repo add NAME --from SOURCE [--branch BRANCH] [--local | --upstream URL] [--upstream-branch BRANCH]"},
		Description: []string{"Creates an independent owned store without retaining the onboarding location or modifying the source checkout. URL onboarding sets upstream to that URL and the integration branch. Local onboarding uses its origin URL and origin tracking branch when configured, otherwise the integration branch name. Without an origin it stays local-only. --local leaves branch tracking unset; --upstream and --upstream-branch override the Git tracking destination. No extra upstream fetch is performed during onboarding."},
		Options:     []helpOption{{"--from SOURCE", "Local source checkout or credential-free Git URL."}, {"--branch BRANCH", "Integration branch; defaults to the source's default branch."}, {"--local", "Onboard without an upstream."}, {"--upstream URL", "Override the inferred integration destination."}, {"--upstream-branch BRANCH", "Override the remote branch name."}},
	},
	"repo show": {
		Summary: "Show registered repository metadata", Usage: []string{"wi repo show [NAME]"},
		Description: []string{"Shows the owned Git store, selected integration branch, current Git tracking, and archive state. Use repo status for ahead/behind observations."},
	},
	"repo list": {
		Summary:     "List registered repositories",
		Usage:       []string{"wi repo list [--all]"},
		Description: []string{"Lists active names, integration branches, state, and upstream URL/branch or untracked. Untracked means the integration branch has no upstream tracking, even if an origin remote exists. --all includes archived repositories marked archived. JSON combines registry metadata with a live Git upstream observation, marked upstream_source: git, and archived: true on archived entries."},
		Options:     []helpOption{{"--all", "Include archived repositories."}},
	},
	"repo archive": {
		Summary:     "Hide a repository and stop new item creation",
		Usage:       []string{"wi repo archive [NAME]"},
		Description: []string{"Records repository.archived and hides it from the default repository list. New items are rejected, including when inheriting the repository from the current item. The name remains reserved. Existing items and running agents remain usable and untouched. Git stores, branches, unpushed commits, dirty worktrees, and external checkouts are preserved; no cleanliness or push checks are needed. Repeating archive is a no-op. IDs may also be used as selectors. There is no repository deletion command."},
		SeeAlso:     []string{"repo restore", "repo list"},
	},
	"repo restore": {
		Summary:     "Make an archived repository available again",
		Usage:       []string{"wi repo restore [NAME]"},
		Description: []string{"Records repository.restored and allows new items again without materializing a workspace or runtime. Repeating restore on an active repository is a no-op. IDs may also be used as selectors."},
		SeeAlso:     []string{"repo archive"},
	},
	"repo rename": {
		Summary:     "Rename a registered repository",
		Usage:       []string{"wi repo rename [OLD] NEW"},
		Description: []string{"Changes the unique repository name and records repository.renamed. IDs, item references, branches, worktrees and conversations remain unchanged. The old name stops resolving. Renaming to the current name is a no-op."},
		Examples:    []string{"wi repo rename infra netfabric-infra"},
	},
	"daemon": {
		Summary:     "Run and inspect the authoritative local coordinator",
		Usage:       []string{"wi daemon <start|serve|status|stop|doctor>"},
		Description: []string{"The daemon is the authoritative per-data-root event store and the only writer of canonical state.", "Clients contact the generated API and start an unmanaged daemon when needed. Compatibility is checked through the reported API major version. With [daemon] managed = true in config.toml, a service manager owns it: wi never starts, stops or replaces it, and the daemon refuses shutdown requests."},
		SeeAlso:     []string{"daemon start", "daemon serve", "daemon status", "daemon doctor", "daemon stop"},
	},
	"daemon start": {
		Summary:     "Start the coordinator in the background",
		Usage:       []string{"wi daemon start"},
		Description: []string{"Starts one detached daemon for the current data root and waits for readiness. Output is appended to a bounded user-only log under the per-data-root XDG state directory."},
	},
	"daemon serve": {
		Summary:     "Serve the coordinator in the foreground",
		Usage:       []string{"wi daemon serve"},
		Description: []string{"Opens the central database and serves the versioned user-only Unix socket until stopped or signaled. Service managers run this."},
	},
	"daemon status": {
		Summary:     "Inspect a running coordinator",
		Usage:       []string{"wi daemon status"},
		Description: []string{"Reports the daemon's health and problems, the size of its database and how much of the file is free, and what fills it: command receipts, event history, event IDs and other records, as last measured (shortly after the daemon starts, then hourly)."},
	},
	"daemon doctor": {
		Summary:     "Validate the running coordinator and native sources",
		Usage:       []string{"wi daemon doctor"},
		Description: []string{"Checks connectivity, schema metadata, and the latest native Conversation import warnings."},
	},
	"daemon stop": {
		Summary:     "Stop a running coordinator",
		Usage:       []string{"wi daemon stop"},
		Description: []string{"Requests graceful coordinator shutdown."},
	},
	"shutdown": {
		Summary: "Stop all wi runtimes, terminals, and the daemon",
		Usage:   []string{"wi shutdown [--force]"},
		Description: []string{
			"Stops every tracked agent runtime, waits for process exit, closes canonical wi tmux sessions, closes orphaned tmux sessions only when their session environment proves wi ownership, and stops the daemon last. It never uses broad process-name matching or kills the tmux server.",
			"Without --force, busy agents and unavailable control sockets are reported and left running. --force requests abort and shutdown, then signals only process groups whose recorded PID start time and group identity still match.",
			"When invoked from tmux or an agent runtime, wi starts a detached worker so the shutdown can finish after closing the caller's own process and session. The command prints the user-only result log path.",
		},
		Options: []helpOption{{"--force", "Abort busy turns and terminate verified runtime process groups if graceful shutdown times out."}},
		SeeAlso: []string{"agent runtime stop", "terminal close", "daemon stop"},
	},
	"config": {
		Summary:     "Inspect the daemon's effective global configuration",
		Usage:       []string{"wi config [show] [--origins] [--show-sensitive]", "wi config get KEY [--origins] [--show-sensitive]", "wi config drivers [--show-sensitive]", "wi config plugins"},
		Description: []string{"Read-only queries through the daemon API, with built-in defaults. May start an unmanaged daemon if it is absent. The daemon loads configuration and plugin schemas; value queries do not run checkout hooks or inspect worktrees. Repository policy is managed by wi repo settings and agent profiles by wi agent profile, not configuration files. A missing file means the built-in defaults; a file that exists must be valid.", "Driver-specific settings and custom driver commands are redacted by default because they can contain secrets. --show-sensitive reveals them, including in JSON. get prints a plain scalar or dotted settings in text; --origins adds source information. --json emits the API GetConfigResponse with the selected value encoded in config_json. Unknown keys exit 3."},
		Options:     []helpOption{{"--origins", "Wrap output with effective value and plugin option origins."}, {"--show-sensitive", "Reveal sensitive plugin settings, opaque driver settings, and custom commands."}},
		Examples:    []string{"wi config get deep_work.max_active", "wi config show --json"},
		SeeAlso:     []string{"info", "config show", "config get", "config drivers", "config plugins", "agent profile"},
	},
	"config show":    {Summary: "Show global settings with built-in defaults", Usage: []string{"wi config show [--show-sensitive]"}, Description: []string{"Outputs sorted dotted settings in text. --json emits the API GetConfigResponse with effective settings encoded in config_json. Driver-specific values and commands are redacted unless --show-sensitive is supplied. Repository entity settings are separate; project files and environment rules are not evaluated."}, SeeAlso: []string{"config"}},
	"config get":     {Summary: "Query one configuration key or section", Usage: []string{"wi config get KEY [--origins] [--show-sensitive]"}, Description: []string{"Use dot-separated JSON keys, such as deep_work.max_active, item.defaults.labels, agent.startup_message, or drivers.pi.defaults. Unknown keys exit 3. Scalars print directly in text. --origins adds value sources; --json emits the selected value inside the API config_json field."}, SeeAlso: []string{"config"}},
	"config plugins": {Summary: "Inspect registered plugin option schemas", Usage: []string{"wi config plugins [--json]"}, Description: []string{"Returns option schemas from the common native/executable plugin catalog, including declarative third-party manifests. Includes defaults, types, sensitivity and repository scope. Queries the daemon registry without running plugin hooks or automation."}, SeeAlso: []string{"config"}},
	"config drivers": {Summary: "Inspect configured drivers and their defaults", Usage: []string{"wi config drivers [--show-sensitive]"}, Description: []string{"Queries the drivers section, including built-in drivers. Custom commands and opaque defaults are redacted unless --show-sensitive is supplied. The query does not invoke a driver; daemon startup may discover installed profiles."}, SeeAlso: []string{"config"}},
	"info": {
		Summary:     "Show resolved paths for the current wi data root",
		Usage:       []string{"wi info [key]"},
		Description: []string{"Without a key, prints all resolved data, configuration, state, runtime, and socket paths. With a key, prints only its value for use in scripts. Contacts the daemon API to check compatibility and may start an unmanaged daemon if absent. Path keys are resolved for the caller's XDG environment; --json without a key returns the API daemon information."},
		Examples:    []string{"wi info", "wi info socket", "wi info --json"},
	},
	"version": {
		Summary:     "Show the baked-in build version",
		Usage:       []string{"wi version"},
		Description: []string{"Development builds derive a unique version from Go's embedded Git revision and report dirty state. Release builds may inject a release name at link time. JSON reports the running daemon: its version, API version, data root and start time."},
	},
	"new": {
		Summary: "Create a durable work item",
		Usage:   []string{"wi new --title <text> [options]", "wi new --untitled [options]", "wi new --prompt-template NAME [--about TARGET] [--var KEY=VALUE]... [options]"},
		Description: []string{
			"Normally creates a work item in backlog. Durable metadata and DESCRIPTION.md are written immediately; no terminal session, conversation or agent process is started. Creation runs in the daemon through the API. Items begin with an absent managed-slot checkout. Select a registered repository with --repo NAME, or inherit the current item’s repository. Without --base, the immutable starting commit comes from the resolved upstream, with no fallback to HEAD. An item's agent defaults to its creating item in the same repository; people and cross-repository delegations default to the integration branch. Explicit --upstream wins; --no-upstream selects the integration branch. When the resolved upstream is the integration branch, the repository has a remote upstream and repo.follow_upstream is fast-forward (the default), the branch is first fetched and fast-forwarded like wi repo sync; if that fails or the histories diverged, the item starts from the local branch with a warning. An explicit --base never fetches.",
			"With --start, the item moves to active and an unattached agent receives the global agent.startup_message through runtime control. --prompt supplies that message and implies --start; it never changes DESCRIPTION.md. --desc-file remains the durable task description. TUI mode is the default (headless when an item's agent runs the command): it creates the normal tmux runtime for later entry but does not switch or attach the caller. Use --agent-mode headless for an explicitly headless runtime. If startup or delivery fails, the command reports the durable partial outcome instead of deleting the item.",
			"Run by an item's agent, wi new delegates: the new item is owned by the agent's item, whose agent follows it up and is sent a notice when it finishes a turn or waits on a question. It is left out of your list; the owning item's page shows it, and wi edit --owner me takes it.",
			"Use --desc-file for a backlog item's self-contained multiline description. Labels are repeatable and augment defaults from user config and WI_ITEM_DEFAULT_LABELS; use --no-default-labels to opt out. Deep work is a built-in attribute, not a label.",
		},
		Options: []helpOption{
			{"--title <text>", "Explicit title; overrides frontmatter. Required without --untitled or --prompt-template."},
			{"--prompt-template NAME", "Render in the daemon; body becomes the description and, with --start, the first message. An absent title is generated."},
			{"--var KEY=VALUE", "Custom template variable; repeatable."},
			{"--about TARGET", "Create in the target repository at its captured revision. A merge request or captured revision is required. Template access may grant view or message if the creator can grant it."},
			{"--untitled", "Use the editable title Untitled task and an item-<ID suffix> slug unless --slug is supplied. Cannot be combined with --title."},
			{"--desc-file <path>", "Read DESCRIPTION.md content from a file."},
			{"--start", "Start an unattached agent and send the configured startup message."},
			{"--prompt <text>", "Start an agent and send this message without changing the description; implies --start."},
			{"--agent <name>", "Select a named agent profile; omitted uses default_agent from config."},
			{"--place PROFILE", "Select a placement profile for the item's checkout and agent."},
			{"--env NAME", "Give the item a named environment of its repository (wi env), over the repository's default. Needs write on the environment for an agent, and a placement isolated enough for it."},
			{"--fresh-slot", "Give the item a new slot at each claim, never a warm one another item released, and destroy its slot when it is released instead of keeping it for others. Recorded on the item."},
			{"--model <model>", "Choose the item's model, overriding the profile's. Stored as given; the driver checks it when the agent starts."},
			{"--reasoning <level>", "Choose the item's reasoning level: off, minimal, low, medium, high, xhigh, or max. Drivers and models accept a subset."},
			{"--agent-mode <mode>", "With --start or --prompt, start tui (default) or headless (default for an item's agent)."},
			{"--slug <slug>", "Set the initial active slug; must be unique."},
			{"--label <label>", "Add a label after inherited defaults; repeatable."},
			{"--no-default-labels", "Do not inherit user or repository default labels."},
			{"--deep", "Mark the item as deep work."},
			{"--repo <name>", "Select a registered repository; overrides the current item’s repository."},
			{"--upstream <item|branch>", "Record where the item starts and merges back. Items use their usual selectors; branch:NAME disambiguates. An explicit --base wins for creation; an upstream item without a branch supplies its immutable starting commit. Independent of ownership."},
			{"--no-upstream", "Explicitly use the integration branch instead of defaulting to the creating item. Cannot combine with --upstream."},
			{"--base <revision>", "Use a named branch, tag, or commit from the owned store. ^ selects integration. HEAD, @, - and contextual expressions resolve in the current claimed worktree, or fail if context is missing or the repository differs. A commit only the calling agent's clone slot has is first copied from it into the store."},
		},
		Environment: []helpOption{{"WI_ITEM_DEFAULT_LABELS", "Comma-separated additive default labels."}, {"WI_API_SOCKET", "Use the daemon's socket mounted at this absolute path, as in a sandbox; the daemon is never started from it."}, {"WI_ITEM_CREDENTIAL_FILE", "Set by wi in an agent's environment: calls act as that item's agent."}},
		Examples: []string{
			`wi new --label follow-up --desc-file handoff.md --title "Investigate refresh race"`,
			`wi new --desc-file handoff.md --start --title "Investigate refresh race"`,
			`wi new --desc-file audit.md --start --agent-mode headless --prompt "Read wi show and run the audit." --title "Audit dependencies"`,
			`wi new --deep --repo api --title "Redesign authentication"`,
			`wi new --model opus --reasoning xhigh --desc-file plan.md --start --agent claude --title "Plan the migration"`,
			`wi new --base=@ --title "Build on this task"`,
			`wi new --base=^ --title "Independent task"`,
			`wi new --untitled --repo api`,
		},
	},
	"list": {
		Summary: "List and filter work items",
		Usage:   []string{"wi list [options]"},
		Description: []string{
			"By default, the table groups open work by actionability and leaves out items owned by other items. Closed items are hidden unless selected with --closed, --all, or --state closed. Use --sort to see a single table in a different order.",
			"--json prints the API ListItemsResponse, with full IDs, created_at and updated_at timestamps, and attention_group when sorted by attention. The list is unpaged unless --limit is set. When the JSON response contains next_page_token, repeat the same query with --page-token to continue. Changes to the results can shift later pages.",
			"Active items with an open blocker appear under WAITING, outside the attention ranking, unless the agent responded since the item was last read: that unread response puts the item back in NEEDS ATTENTION until it is read. Unread titles are bold (or marked unread without color). What an item waits for follows its name in yellow (a blocker's label such as #1234, or a compact form like until Fri 09:00 or on api-schema), and closed items show their RESOLUTION.",
			"Label rules are additive. A bare label or +label requires that label; -label excludes it. All positive labels must match and no negative label may match.",
			"Global defaults use labels = [\"+team\", \"-personal\"] in the [list] section of config.toml. WI_LIST_LABELS accepts comma-separated rules. CLI rules use repeatable --label flags.",
			"Rules merge by source precedence: config list.labels < WI_LIST_LABELS < CLI --label. A higher-precedence rule replaces only the same normalized label while unrelated inherited rules remain. Within one source, rules are processed left-to-right and the later rule wins for the same label. The token ! clears all inherited rules before subsequent tokens are applied.",
			"Within NEEDS ATTENTION, [attention] priority selects the ranking strategy. The current recent-request strategy orders non-deferred items by newest observed user prompt, then deferred items by oldest attention.deferred event. API observations expose requested, completed, read and deferred timestamps.",
		},
		Options: []helpOption{
			{"--label <rule>", "Apply a label rule; repeatable. Forms: label, +label, -label, !."},
			{"--repo <name-or-id>", "Filter by registered repository."},
			{"--state <state>", "Filter by backlog, active, or closed."},
			{"--closed", "Show closed items only."},
			{"--all", "Show open and closed items."},
			{"--delegated-by <item>", "List only the items that item's agent delegated."},
			{"--include-delegations", "Include delegated items the caller can view. Cannot combine with --delegated-by."},
			{"--sort <order>", "attention (default), created (oldest first), created-desc (newest first), or updated (most recently updated first)."},
			{"--limit <count>", "Maximum number of items per page. Zero (default) returns all remaining matches."},
			{"--page-token <token>", "Continue a previous list query from its next_page_token."},
			{"--ids", "Show ID prefixes in active text output."},
			{"--no-agent", "Hide agent/worktree columns and skip live inspection."},
			{"--inspect", "Refresh agent/worktree observations before listing."},
		},
		Environment: []helpOption{
			{"WI_LIST_LABELS", "Comma-separated label rules overlaid on config; e.g. +team,-blocked or !,+personal."},
			{"NO_COLOR", "Disable colored text output."},
		},
		Examples: []string{
			`wi list --label backend`,
			`wi list --label +backend --label +jira --label -blocked`,
			`WI_LIST_LABELS="+personal,-jira" wi list`,
			`WI_LIST_LABELS="!,+personal" wi list --json`,
			`wi list --repo api --state backlog --include-delegations --label '!' --label worker --sort created --limit 10 --json`,
		},
	},
	"edit": {
		Summary: "Edit work item metadata together",
		Usage:   []string{"wi edit [--item <selector>] [options] [item]"},
		Description: []string{
			"Edits title, description, labels, and deep-work classification in one validated request. With no edit flags, opens title and description in VISUAL, EDITOR, or vi. Defaults to the current item; closed items can be selected by ID. State, slug, branch, checkout, conversation, and runtime remain unchanged; no prompt is sent.",
			"The editor uses a private draft with a Title: line, a blank line, then description text. Concurrent item or description changes refuse the edit rather than overwriting them; failed drafts are retained. Description content stays on disk and is staged for crash recovery. A post-commit filesystem failure reports the retained edit and pending description instead of claiming rollback.",
		},
		Options: []helpOption{
			{"--item <selector>", "Select an item; defaults to the current item."},
			{"--title <text>", "Replace the non-empty, single-line UTF-8 title; at most 512 bytes."},
			{"--desc-file <path>", "Replace the UTF-8 description from a file; at most 4 MiB. An empty file clears it."},
			{"--label <label>", "Add a label; repeatable."},
			{"--remove-label <label>", "Remove a label; repeatable. Cannot also add the same label."},
			{"--deep", "Mark as deep work."},
			{"--no-deep", "Clear deep work; cannot be combined with --deep."},
			{"--upstream <item|branch>", "Change the merge destination without changing provenance or rebasing. The branch must exist; item upstreams must be in the same repository and cannot form cycles."},
			{"--no-upstream", "Clear the recorded upstream, returning to the integration branch. Cannot combine with --upstream."},
			{"--env NAME", "Give the item a named environment of its repository, or another one, while its agent is stopped and it holds no container slot (shelve it first)."},
			{"--no-env", "Take the item's environment away; the repository's default still applies. Cannot combine with --env."},
			{"--owner <me|item>", "Give the item another owner: me takes an item an agent delegated into your list; an item hands it to that item's agent to follow up. A person's decision only."},
		},
		Examples: []string{`wi edit --title "Clarified objective"`, `wi edit --item auth --desc-file task.md --label backend`, `wi edit --no-deep auth`, `wi edit auth`},
	},
	"auth": {
		Summary:     "Replace the operator's and wi web's credentials",
		Usage:       []string{"wi auth rotate"},
		Description: []string{"Writes new credentials to the files the daemon keeps in its data root (wi info operator-credential) and stops the old ones working at once. The wi command and wi web read the files, so they carry on; any other client holding a copy must read it again. Agents' credentials are unaffected: each ends with its agent's runtime."},
		SeeAlso:     []string{"info"},
	},
	"send": {
		Summary:     "Say something to an item's agent, and optionally wait for its answer",
		Usage:       []string{"wi send (<item> | --item <selector>) [--wait] [--timeout <duration>] [--follow-up] [--image <path>] [--file <path> | --stdin | <message...>]", "wi send (<item> | --item <selector>) --withdraw <client-message-id>"},
		Options:     []helpOption{{"--item <selector>", "The item, instead of the first argument."}, {"--wait", "Wait for the turn to settle and print the agent's last reply."}, {"--timeout <duration>", "How long --wait waits; default 30m."}, {"--follow-up", "Deliver only after the current turn fully settles. While the agent works, wi holds it until then, and prints the ID that withdraws it."}, {"--client-message-id <id>", "The message's ID, which makes sending it again harmless."}, {"--withdraw <id>", "Take back a follow-up wi still holds, sent with this ID; refused once the agent took it."}, {"--image <path>", "Attach an image; repeatable, up to four files and 8 MiB total. Text is optional with images."}, {"--stdin", "Read the message from standard input."}, {"--file <path>", "Read the message from a file."}, {"--prompt-template NAME", "Render with item.* and recorded about target.* variables; conflicts with raw message input."}, {"--var KEY=VALUE", "Custom template variable; repeatable."}},
		Description: []string{"Sends the message as the dashboard does: a running agent that is busy is steered, an idle one starts a turn, and an item with no agent running starts one, headless, with the message. With --wait the command waits for the turn the message started to settle and prints the agent's last reply: another item's agent asking gets the answer as the command's result. Run by an item's agent, the message reaches the other agent in an envelope naming the sender; you are identified automatically."},
		Examples:    []string{`wi send parser-fix --wait "Do the checks pass?"`, `wi send reviewer --follow-up --file notes.md`},
		SeeAlso:     []string{"agent", "access"},
	},
	"access": {
		Summary: "Grant agents access to items, repositories, branches and profiles",
		Usage:   []string{"wi access [list]", "wi access grant (--item <selector> | --every-item) (--on <selector> | --on-repo <repo> | --on-branch <branch> --repo <repo> | --on-profile <name> | --on-placement-profile <name> | --on-env <name> [--repo <repo>] | --everything [--repo <repo>]) --level <level> [--for <duration> | --until <time>]", "wi access revoke <entry-id>", "wi access requests [--item <selector>]", "wi access dismiss --item <selector> --on <selector>"},
		Description: []string{
			"Each level includes those below: view reads the item, conversation and workspace; message adds messages, notes, blockers, review captures, comments and verdicts; write changes workspace files, commits and merges branches; control edits the item, drives its agent and shelves; manage closes, reopens and grants access. The old integrate level is refused: choose control or write instead.",
			"An item's agent has write on itself (it works in its checkout and moves its branch, but editing the item, driving its own agent and answering its questions are its owner's), manage on its delegations and message on its owner. Every owner above an item has manage. Merging needs write on the resolved target and, on the source item, being its own agent, its outstanding merge request for that revision and target, or write. No agent has write on an integration branch unless granted: agents request merges (wi merge --request), and owners merge. To let every agent merge itself into main: wi access grant --every-item --on-branch main --repo REPO --level write.",
			"A repository environment (wi env) takes write to give it to items, which also lets an agent work in another item that holds it; view lets an agent read its variables. An item's agent sees its own item's environment.",
			"A repository takes view (see it, list and search its files, read its status and settings) or write (also file items in it and sync it). An item's agent has write on its own item's repository and nothing on others: filing work in another repository, or reading it, takes a grant. Repository lists show an agent only what it may view. Item access in one repository takes --everything --repo REPO: that level on every item in it, now and later, and on none elsewhere; it neither needs nor implies --on-repo.",
			"Manage on a target permits granting any level there. View or message may be passed down to delegations; write and control never pass down. Branch and every-item grants are the repository admin's. Granting again replaces an entry's level and its expiry. An agent's grants end when the items they join close. Deleting items, changing owners and administering repositories, profiles, schedules or the daemon remain the operator's.",
			"A grant lasts until revoked unless --for (30m, 1h, 2d) or --until (RFC 3339, or YYYY-MM-DD HH:MM local time) ends it; from then on it grants nothing and is no longer listed. wi access shows when each entry ends, and the grantee's notice says so.",
			"A refused agent is told which level it lacks and the command to grant it, with --for 1h: to let one action through, run it as is; drop --for to grant until revoked.",
			"A refusal is also kept as an access request, across daemon restarts, until it is granted, dismissed, or either item closes: wi access requests lists them, and wi access dismiss forgets one without granting it. On an item you own, a request is one of its actions: wi list marks it \"access request\" and wi show names the grant command.",
		},
		Examples: []string{"wi access", "wi access grant --every-item --everything --level view", "wi access grant --item reviewer --on parser-fix --level control", "wi access grant --item planner --on reviewer --level message --for 1h", "wi access grant --item builder --on-branch main --repo workitem --level write", "wi access grant --item builder --on-profile pi --level view", "wi access grant --item planner --on-repo biskoui --level write", "wi access grant --item deployer --on-env deploy --level write", "wi access grant --item planner --everything --repo biskoui --level control"},
		SeeAlso:  []string{"edit"},
	},
	"show": {
		Summary:     "Show durable task context and metadata",
		Usage:       []string{"wi show [--item <selector>] [item]"},
		Description: []string{"Prints durable metadata and the hydrated DESCRIPTION.md contents, then the item's pending actions (a reply to read, a merge to approve, a question to answer, access to grant), each with the command that does it. Text labels the merge upstream separately from the repository's remote upstream, and names the ref used for ahead/behind counts. --json emits the API GetItemResponse containing item, description, observation and branch comparison. If no item is supplied, resolves the current item from WI_ID, tmux, or the current claimed checkout."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples:    []string{`wi show`, `wi show --item auth`, `wi --json show 01KZ39T`},
	},
	"state": {
		Summary:     "Inspect or change durable lifecycle state",
		Usage:       []string{"wi state <show|set> [options]"},
		Description: []string{"This durable-item primitive changes lifecycle state only. It never creates, enters, inspects, closes, or releases worktree, terminal, or runtime resources."},
		SeeAlso:     []string{"state show", "state set"},
	},
	"state show": {
		Summary:     "Show durable lifecycle state",
		Usage:       []string{"wi state show [--item <selector>] [item]"},
		Description: []string{"Reads backlog, active, or closed without inspecting workspace or agent resources."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"state set": {
		Summary:     "Set durable lifecycle state without workspace effects",
		Usage:       []string{"wi state set <backlog|active|closed> [--item <selector>] [--force] [item]"},
		Description: []string{"Performs a legal state transition and appends a durable event. Workspace resources are deliberately left unchanged. Setting closed records the completed resolution and clears the active slug; setting a closed item to backlog allocates a fresh slug and clears its resolution. "},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--force", "Override deep-work capacity only when setting backlog to active."},
		},
		Examples: []string{`wi state set active --item auth`, `wi state set backlog auth`},
	},
	"delete": {
		Summary:     "Irreversibly delete closed work-item case files",
		Usage:       []string{"wi delete --yes [--item <selector>] [item]", "wi delete --closed --yes"},
		Description: []string{"Deletes the complete work-item case file, including its description and conversations. Deletion requires closed state and refuses live agent runtimes, tmux terminals, or materialized checkouts. --closed validates every closed item before deleting any of them."},
		Options: []helpOption{
			{"--item <selector>", "Select one closed item explicitly."},
			{"--closed", "Delete all closed items after validating the complete set."},
			{"--yes", "Confirm irreversible deletion."},
		},
		Examples: []string{`wi delete --yes --item 01KZ39T`, `wi delete --closed --yes`},
	},
	"attention": {
		Summary:     "Inspect attention activity, ranking, deferral, and read state",
		Usage:       []string{"wi attention <activity|defer|queue|read|unread> [options]"},
		Description: []string{"Attention facts and ranking are independent of lifecycle state mutation and workspace navigation."},
		SeeAlso:     []string{"attention activity", "attention defer", "attention queue", "attention read", "attention unread", "next"},
	},
	"attention activity": {
		Summary:     "Show prompt, completion, and defer timestamps",
		Usage:       []string{"wi attention activity [--item <selector>] [item]"},
		Description: []string{"Shows the latest facts used to rank attention. Timestamps are derived from native conversation history and the work-item event log."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"attention defer": {
		Summary:     "Move a NEEDS ATTENTION item to the back of the queue",
		Usage:       []string{"wi attention defer [--item <selector>] [item]"},
		Description: []string{"Records attention.deferred for an active item without inspecting agent or workspace eligibility. It never changes lifecycle state or workspace resources. Most interactive navigation should use wi next --defer, which conditionally defers only a current NEEDS ATTENTION item."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"attention read": {
		Summary:     "Mark the agent's responses read",
		Usage:       []string{"wi attention read [--item <selector>] [item]"},
		Description: []string{"Records attention.read. Reading never moves an item that is not waiting; a waiting item with an unread response leaves NEEDS ATTENTION once read. wi switch, the picker, wi next, and opening a web conversation mark the item read."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"attention unread": {
		Summary:     "Mark the latest response unread again",
		Usage:       []string{"wi attention unread [--item <selector>] [item]"},
		Description: []string{"Records attention.unread, for example after opening a conversation without reading it. A waiting item returns to NEEDS ATTENTION."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"wait": {
		Summary: "Make an item wait for a time, another item, or something external",
		Usage:   []string{"wi wait [--until WHEN] [--on ITEM] [--for TEXT] [--then MESSAGE] [--item <selector>] [item]", "wi wait --clear [--drop-follow-up] [--item <selector>] [item]"},
		Description: []string{
			"Adds one blocker per condition to a backlog or active item, in one atomic step; combining conditions waits for all of them. Lifecycle state and resources are unchanged; an active waiting item leaves the attention queue and is listed under WAITING with what it waits for.",
			"A time blocker is a snooze: the daemon clears it when the time passes or when you next prompt the item, since prompting means you decided to work on it. Item blockers are cleared when the other item closes; each clearance is recorded in the item's history with its cause. --for events stay until cleared, by you or by automation that tagged them with metadata. --clear stops waiting by clearing every blocker. For structured metadata or clearing one blocker, use wi blocker.",
			"--then gives the blocker a follow-up: a message the daemon sends to the item's agent, as if you had sent it, once the blocker is cleared and the item no longer waits. The agent is started if it is not running. A follow-up is dropped if you prompt the item after the blocker was set, since you have moved on; a time blocker you end by prompting is such a case. Closing the item drops it too.",
			"The daemon also sets usage blockers itself: when an agent stops on a usage limit, the item waits on its provider's usage until a usage check shows quota is back (see wi blocker). Their follow-up, by default \"Continue where you left off.\", is agent.usage_limit_message in the configuration.",
			"Waiting marks the item's current responses read; a later unread response puts it back in NEEDS ATTENTION until it is read.",
		},
		Options: []helpOption{
			{"--until <when>", "Snooze until a time: a duration such as 90m, 4h, or 2d; tomorrow or a weekday such as monday (the next one at 09:00); or a local date/time such as 2026-10-20 or 2026-10-20T09:00."},
			{"--on <item>", "Wait until another work item closes; - chooses it in the picker. Dependency cycles are refused."},
			{"--for <event>", "Wait for an external event, named by the text."},
			{"--then <message>", "Send this message to the agent once the item no longer waits."},
			{"--clear", "Clear every blocker."},
			{"--drop-follow-up", "With --clear, do not send the blockers' follow-ups."},
			{"--item <selector>", "Select an item explicitly."},
		},
		Examples: []string{`wi wait --until 1d`, `wi wait --until tomorrow --then "Run the nightly checks and report"`, `wi wait --on api-schema --then "Rebase on main now that the schema landed"`, `wi wait --until monday`, `wi wait --on api-schema`, `wi wait --on -`, `wi wait --until 3d --on api-schema`, `wi wait --for "security review"`, `wi wait --clear`},
	},
	"blocker": {
		Summary: "Inspect and edit an item's blockers directly",
		Usage:   []string{"wi blocker <add|list|clear> [options]"},
		Description: []string{
			"This primitive operates on the blocker list behind wi wait. Each blocker has an ID (shown by wi blocker list), a kind with its condition (a time, another item, a provider's usage limit, or an external event name), optional structured key=value metadata that automation can match before clearing it, and an optional follow-up message sent to the agent once the item no longer waits.",
			"A usage blocker waits for a provider's usage limit to reset. The daemon sets one when an agent stops on a usage limit, naming the provider (claude, or for Pi the provider of its model, such as codex) and its expected reset as --until. At that time it checks usage again and clears the blocker once quota is back; if quota is still exhausted, it keeps checking. Without usage data for the provider (the usage plugin is off or does not know it) the blocker is retried after an hour. Prompting the item clears it, as it does a time blocker.",
		},
		SeeAlso: []string{"blocker add", "blocker list", "blocker clear", "wait"},
	},
	"blocker add": {
		Summary: "Add one typed blocker",
		Usage:   []string{"wi blocker add --kind <time|item|external|usage> (--until WHEN | --on ITEM | --event NAME | [--provider NAME] [--until WHEN]) [--label TEXT] [--meta key=value]... [--then MESSAGE] [--item <selector>] [item]"},
		Options: []helpOption{
			{"--kind <kind>", "time requires --until; item requires --on; external requires --event; usage takes an optional --provider and expected reset --until."},
			{"--provider <name>", "The usage provider a usage blocker waits on, such as claude or codex."},
			{"--until <when>", "A duration or local date/time."},
			{"--on <item>", "The work item that must close first."},
			{"--event <name>", "The external event the item waits for."},
			{"--label <text>", "Short display form for lists, such as #1234; up to 40 characters."},
			{"--meta <key=value>", "Structured metadata; keys are lowercase letters, digits, '.', '_', or '-'; repeatable, up to 16."},
			{"--then <message>", "A follow-up: sent to the agent once the blocker is cleared and the item no longer waits."},
			{"--item <selector>", "Select an item explicitly."},
		},
		Examples: []string{`wi blocker add --kind usage --provider claude --until 2h --then "Continue where you left off."`, `wi blocker add --kind external --event "security review" --meta issue=SEC-12`, `wi blocker add --kind external --event "API review" --label "API #42" --meta ticket=API-42`},
	},
	"blocker list": {
		Summary: "List an item's blockers",
		Usage:   []string{"wi blocker list [--item <selector>] [item]"},
		Options: []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"blocker clear": {
		Summary: "Clear one blocker or all of them",
		Usage:   []string{"wi blocker clear (--id ID | --all) [--drop-follow-up] [--item <selector>] [item]"},
		Options: []helpOption{
			{"--id <id>", "Clear one blocker."},
			{"--all", "Clear every blocker."},
			{"--drop-follow-up", "Do not send the cleared blockers' follow-ups."},
			{"--item <selector>", "Select an item explicitly."},
		},
	},
	"attention queue": {
		Summary:     "Show the ranked NEEDS ATTENTION queue",
		Usage:       []string{"wi attention queue [--label <rule>]..."},
		Description: []string{"Returns candidates ranked by the configured attention.priority strategy without choosing a successor or entering a workspace."},
		Options:     []helpOption{{"--label <rule>", "Apply the same repeatable label rules as wi list."}},
		Environment: []helpOption{{"WI_LIST_LABELS", "Comma-separated label rules overlaid on config."}},
	},
	"note": {
		Summary: "Add a note to an item's log",
		Usage:   []string{"wi note [--item <selector>] <text>"},
		Description: []string{
			"Appends a short, timestamped note to the item's log: a decision, an abandoned approach, a blocker, a milestone. Notes are append-only and at most 2 KB; attach longer content instead. When the item has a worktree, the note records its HEAD commit.",
			"Notes are quiet: they never count as unread, never raise attention, and are never sent to the agent. The agent endpoint may add them.",
		},
		Options:  []helpOption{{"--item <selector>", "Select an item; defaults to the current item. Put options before the text."}},
		Examples: []string{`wi note "Dropped the cache approach: invalidation races with merge"`, `wi note --item auth "Waiting on the API team's answer"`},
		SeeAlso:  []string{"notes", "attach"},
	},
	"search": {
		Summary: "Find work items by text",
		Usage:   []string{"wi search [--state <state>] [--limit <n>] <query>"},
		Description: []string{
			"Finds items whose title, slug, labels, description, or notes contain every word of the query, ignoring case. Quote a phrase to match it as one term. Attachment names count as notes. Results come first by the strongest field matched (title, labels, description, then notes), then by most recent update; a description or notes match shows an excerpt around it. Closed items are included unless --state narrows the search.",
		},
		Options:  []helpOption{{"--state <state>", "Only backlog, active, or closed items."}, {"--limit <n>", "Show at most n results (default 50)."}},
		Examples: []string{`wi search cache`, `wi search --state closed "session cache"`, `wi --json search otto deploy`},
		SeeAlso:  []string{"list", "notes"},
	},
	"notes": {
		Summary:     "Show an item's notes",
		Usage:       []string{"wi notes [--item <selector>] [item]"},
		Description: []string{"Prints the item's notes, oldest first, with the worktree commit each was taken at. Attaching a file adds a note too. JSON output returns the full records."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples:    []string{`wi notes`, `wi --json notes auth`},
		SeeAlso:     []string{"note", "attachments"},
	},
	"attach": {
		Summary: "Attach a file to an item",
		Usage:   []string{"wi attach [--item <selector>] [--as <name>] [-m <note>] <file>"},
		Description: []string{
			"Copies a file into the item, outside Git: a report, a screenshot, evidence. The original is left alone. Attaching under an existing name replaces it; earlier content stays readable by the digest its note recorded. Each attach adds a note. Files are at most 16 MB. The agent endpoint may attach files.",
			"A file inside the item's checkout is recorded with its path there. Shelving or closing the item removes an untracked file that is still the latest content attached from its path, since the item keeps it; an edited file still counts as uncommitted.",
		},
		Options: []helpOption{
			{"--item <selector>", "Select an item; defaults to the current item."},
			{"--as <name>", "Name the attachment; defaults to the file's name."},
			{"-m <note>", "Record this note instead of \"Attached <name>\"."},
		},
		Examples: []string{`wi attach REPORT.md`, `wi attach --as login-bug.png -m "Login fails after redirect" /tmp/shot.png`},
		SeeAlso:  []string{"attachments", "attachment cat", "notes"},
	},
	"attachments": {
		Summary:     "List an item's attachments",
		Usage:       []string{"wi attachments [--item <selector>] [item]"},
		Description: []string{"Lists each attachment name with its latest content's size and time."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples:    []string{`wi attachments`, `wi --json attachments auth`},
		SeeAlso:     []string{"attach", "attachment cat"},
	},
	"attachment": {
		Summary:  "Read an item's attachments",
		Usage:    []string{"wi attachment cat [--item <selector>] <name|digest>"},
		Examples: []string{`wi attachment cat REPORT.md`},
		SeeAlso:  []string{"attachment cat", "attachments"},
	},
	"attachment cat": {
		Summary:     "Print an attachment",
		Usage:       []string{"wi attachment cat [--item <selector>] <name|digest>"},
		Description: []string{"Prints the latest content attached under a name, or earlier content by the digest a note recorded."},
		Options:     []helpOption{{"--item <selector>", "Select an item; defaults to the current item."}},
		Examples:    []string{`wi attachment cat REPORT.md`, `wi attachment cat --item auth login-bug.png > bug.png`},
		SeeAlso:     []string{"attachments", "notes"},
	},
	"events": {
		Summary:     "Show the durable work-item event log",
		Usage:       []string{"wi events [--item <selector>] [item]"},
		Description: []string{"Prints the compact append-only daemon event journal, including lifecycle, workspace, merge, runtime, and attention.deferred records. JSON output returns structured events."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples:    []string{`wi events`, `wi events --item auth`, `wi --json events auth`},
	},
	"merge": {
		Summary: "Request or merge item work into a local target",
		Usage:   []string{"wi merge [--target BRANCH] [--revision rN] [--approved [--by REVIEWER]...] [--local] [--rebase | --message TEXT | --message-file PATH] [ITEM]", "wi merge [--item ITEM] --request [--target BRANCH] [--rebase | --message TEXT | --message-file PATH]", "wi merge [--item ITEM] --withdraw"},
		Description: []string{
			"--request captures the current checkout as a review revision and records its resolved target, proposed message and merge mode. An item owner is notified after the requesting turn settles; person-owned items appear as ready to merge. --withdraw removes your outstanding request. A request whose content is unchanged since the latest revision reuses that revision rather than capturing another, and becomes outdated when checkout content changes.",
			"A merge uses the outstanding request's revision, target, message and mode by default. --revision rN merges exactly that snapshot and refuses if the checkout differs, including committed changes. Without a request or explicit revision, captures current work. Squash creates one commit; --rebase replays a linear commit series, refusing merge commits. Merge input and result are recorded with the merger's identity; merging consumes the matching merge request but gives no reviewer verdict.",
			"An idle online agent does not hold a merge back; a running turn or capture must finish first. The item's own agent may merge from inside its turn. The checkout must be on its item's branch. Integration runs in the repository store. Conflicts name the affected files and target commits without changing refs or checkouts. Rebase the item and request again; merge never resolves conflicts. Already-contained work succeeds without an empty commit.",
			"ITEM, or --item ITEM, selects the item to merge; without one, the current item. The target is only given with --target.",
			"--approved merges only a revision that carries an approve and that no reviewer's latest verdict asks changes on; otherwise it fails and nothing moves. --by REVIEWER (an item selector, item:ID or user:NAME; repeatable, implies --approved) requires an approve from each one named instead of from anyone. Without --revision or a request, it checks the merge's own capture, which is the reviewed revision when the checkout still holds the same content. Use it when you judge a review is needed: an ordinary merge requires none.",
			"Without a target, merges into the item's recorded upstream, or the repository's integration branch when none is set. --target overrides once without changing that record. An item upstream resolves to its branch; a closed upstream item is refused with instructions to use wi edit --upstream. If its branch does not exist yet, start the upstream item first.",
			"Merging needs write on the resolved target and either the source's own agent, a current request for this revision into this target, or write on the source. Configured remote synchronization runs only for the integration branch, unless --local is used. Source and target refs publish together with compare-and-swap. Successful durable steps remain if a later checkout update fails; inspect partial outcomes before retrying. Unresolved review threads warn but do not block. No push or close is performed.",
		},
		Options:  []helpOption{{"--item ITEM", "Select the source item."}, {"--target BRANCH", "Select an existing local target branch."}, {"--request", "Capture current work and request a merge."}, {"--withdraw", "Withdraw your outstanding merge request."}, {"--revision rN", "Merge exactly this captured revision."}, {"--local", "Skip upstream synchronization."}, {"--rebase", "Preserve the linear commit series instead of squashing."}, {"--message TEXT, -m TEXT", "Set the squash message: a subject line, then a blank line and the body. Defaults to the request's message or the item title."}, {"--message-file PATH", "Read the squash message from a file, or from standard input with -."}, {"--approved", "Merge only an approved revision."}, {"--by REVIEWER", "Require this reviewer's approval; repeatable."}},
		Examples: []string{"wi merge --request --message 'Reviewed feature'", "wi merge --request --message-file MERGE_MESSAGE.md", "wi merge --withdraw", "wi merge auth --revision r3 --local", "wi merge auth --approved --by review-auth", "wi merge --rebase", "wi merge --local --target develop"},
	},
	"placement": {
		Summary:     "Manage placement profiles and inspect slot drivers",
		Usage:       []string{"wi placement profile list", "wi placement profile add|put NAME [--driver DRIVER] [options] [KEY=VALUE...]", "wi placement profile remove NAME", "wi placement drivers [DRIVER]", "wi placement default [PROFILE] --repo NAME|--installation", "wi placement doctor PROFILE [--command NAME]", "wi placement collect [--profile NAME [--repo REPO]]"},
		Description: []string{"Placement profiles select where checkouts and agents run. They are separate from agent profiles. add refuses an existing name; put replaces the complete profile but its environment, which wi env --place changes. Mutations use the list revision to reject concurrent changes. default reads or sets the placement profile of a repository's new items, or with --installation of every repository without its own; an empty PROFILE clears it, a repository's to the installation's and the installation's to local.", "doctor checks a profile in a throwaway slot; both it and collect run as jobs. Every driver whose slots persist reuses them: release keeps a slot warm and a later claim of the same repository, profile and named environment revision takes it, cleaned (see wi workspace release). A profile is a trust level: items placed with it may use the same slot one after another, and what one leaves in its home directory or caches the next one uses. collect destroys orphan slots, which no claim names and no pool keeps warm, and keeps warm ones; collect --profile NAME [--repo REPO] destroys that profile's warm slots instead (local: the worktrees no claim holds), to start the profile from nothing. wi new --fresh-slot gives one item a slot of its own, and release, shelve and close --destroy destroy a slot instead of keeping it. Collecting needs the installation admin.", "The built-in process sandboxes, seatbelt on macOS and bwrap on Linux (with bubblewrap and passt installed), run a slot's processes under a deny-by-default policy around its own clone: they take checkout mode clone and isolation up to process, apply pass_environment and nothing else of the daemon's environment, and run TUI agents in a private tmux. Their settings are dir, executables, executables_default (system, the default: the system's, package managers' and the daemon's PATH programs, those of PATH directories in the home directory one by one; or listed: shells, Git, base tools and executables only), read, write, connect (Unix sockets of the host, such as Nix's daemon), home, environment, network (https, outbound or none), localhost (serve and reach ports of this machine, other local servers such as wi web included; off by default), exec_slot (run programs from the slot itself; on by default, off with listed) and terminals. read, write, connect and home refuse the home directory, the directories directly in it, its secret directories and wi's own directories. Creating or changing a sandbox profile is the installation admin's. A bwrap profile is refused where the kernel keeps user namespaces from programs, as Ubuntu does by default.", "Limits of process isolation: network https reaches anything listening on port 443 anywhere but this host, local network and internal services included, so an agent's login in the slot plus that rule is an exfiltration path by design (use network none when the work needs none). It protects the host from the agent, not the agent's own login from what it runs: a login shared through home is readable in the slot, and one in write (Pi's auth.json) can be changed or replaced by the agent. A TUI agent's private tmux may open terminals the user opens later, and read what is typed there; run untrusted work headless, or set terminals false, which refuses TUI agents. Repository files, often secrets such as .env, are copied into every slot of the repository: the network rule decides where they can go, and the doctor names the repositories on the profile that have them.", "The built-in container drivers, docker and apple (Apple container, macOS only, one VM per slot), run a slot in a container of an image that has Git, a POSIX shell, tmux and the agents, which the profile's image setting names; scripts/build-slot-image [--engine docker|apple|both] builds one and tags it wi-slot on each engine. They take checkout mode clone. wi relays everything through the slot's exec: it uploads its own Linux build, runs a slot agent there that carries the agent's API, events and live content, and runs TUI agents in a private tmux in the container. They apply pass_environment and nothing else of the daemon's environment. Their settings are image (required), network (an engine network name; none for no network; host is refused), user, cpus, memory, pull (docker only) and cli (the engine's executable). Their isolation is container (docker) or vm (apple). A slot's container has no Linux capabilities but root's CAP_CHOWN, which wi uses once to give the slot's user its /wi directory; a docker slot also runs with no-new-privileges and at most 4096 processes. The docker driver uses the daemon's DOCKER_HOST or docker context.", "Limits of container isolation: the default network of either engine reaches the internet, the host's own services (through the engine's gateway, and host.docker.internal for docker) and the local network. wi needs no network in the slot: everything it carries crosses the slot's exec. Use network none when the work needs none; an agent that calls its provider's API needs a network until wi offers a filtered one. The slot's conversation copy comes back to the host as the agent writes it, and replaces the host's canonical copy, which is what people read afterwards: as on the host, it is the agent's own record. What a runtime's mirrors hold on the host is bounded, 1 GiB a file and 4 GiB together.", "The built-in ssh driver runs a slot on another machine, reached with this host's OpenSSH client; its isolation is none. It takes checkout mode clone, and wi relays everything as for a container. The machine needs a POSIX shell, Git, tmux for TUI agents and the agents, on Linux. Its settings are host (required; an alias of the OpenSSH configuration works), port, user, identity_file, known_hosts, ssh_config, root (default ~/.wi-slots), options (OpenSSH KEY=VALUE options) and ssh (the client). The client never prompts: the key needs no passphrase or an agent, and the host key must be known. An agent in a relayed slot works on while the connection to it is lost; wi reconnects, and what it did meanwhile arrives once. wi agent status says reconnecting, then unreachable. The slot stops an agent no host came back to within the profile's orphan timeout.", "Limits of other slot drivers: with checkout mode worktree they run in the shared host worktree, and with checkout mode clone the slot holds its own clone, with no remote, that wi exchanges with the store by bundles; either way isolation is none; terminals are refused, so their agents run headless; pass_environment is validated and pinned but not applied. A driver whose slots persist has its slot kept warm at release (stopped where the driver can) and taken by a later claim of the same repository, profile and named environment revision: what runs in it is stopped, wi's files for the previous item removed, a clone's Git state made afresh around its objects, and its checkout cleaned like a worktree's; its home directory and caches carry over, so reuse is for items trusted alike. A warm slot made from other driver settings, or under an older revision of its environment, is destroyed instead, and a profile's pool limit counts warm slots. A taken warm slot is first checked to be writable where wi writes (its root, a clone's checkout and Git directory): one that is not, as a VM's filesystem left read-only by a full host disk, is destroyed and the claim gets a new slot, with a warning. A profile's warm limit (default 4 per repository) bounds what stays warm after a peak: a release beyond it destroys its slot. A claim keeps the driver command it was pinned with, even after the driver is removed from slot_drivers. A profile that unclaimed items name cannot be removed."},
		Options: []helpOption{
			{"--driver DRIVER", "Slot driver; defaults to host. wi placement drivers lists them, and wi placement drivers DRIVER its settings."},
			{"--label LABEL", "Display label."},
			{"--checkout-mode MODE", "Checkout mode."},
			{"--isolation POLICY", "Isolation policy: none, process, container or vm, no more than the driver enforces."},
			{"--pass-environment NAME", "Pass this environment variable; repeatable. Applied by the process sandboxes."},
			{"--pool-limit N", "Most slots the profile keeps at once, running and stopped, across repositories; a claim beyond it is refused until another item's slot is released. 0, the default, sets no limit. Not for the host driver. Distinct from --warm-limit, which bounds idle slots and never refuses a claim."},
			{"--warm-limit N", "Most released slots the profile keeps warm for each repository; a release beyond it destroys its slot instead of keeping it warm. 0 keeps none warm; unset keeps the default of 4, which the built-in local profile uses too. Worktrees count per repository, whichever profile released them. put without it resets the default."},
			{"--orphan-timeout DURATION", "How long an agent in a relayed slot (docker, apple, ssh) works on while this host cannot reach it, before the slot stops it, such as 12h; 24h unless set. It applies to claims made later. put without it resets the default."},
			{"--set KEY=VALUE", "Driver config value, read as the type the driver gives the setting: a list is a JSON array or A,B; a map a JSON object or A=1,B=2; repeatable."},
			{"--set-secret KEY=SECRET", "Driver config value kept as a secret: names one set with wi secret set. The daemon gives its value to the driver alone, on each call; repeatable."},
			{"--profile NAME", "With collect: destroy this profile's warm slots, instead of orphan slots. local names the host worktrees no claim holds; one with changes to tracked files is left."},
			{"--repo REPO", "With collect --profile: only the warm slots of this repository."},
		},
		SeeAlso: []string{"new", "start", "access", "secret"},
	},
	"start": {
		Summary: "Start an existing backlog item",
		Usage:   []string{"wi start [--agent-mode <tui|headless>] [--model <model>] [--reasoning <level>] [--force] [--skip-setup] [--refresh] [--place PROFILE] <slug>"},
		Description: []string{
			"Resolves the selector through ItemService.ResolveItem. IDs, slugs, --item and current-item context are supported; ambiguous selectors fail rather than choosing a match.",
			"Transitions backlog -> active, enforces deep-work capacity, materializes the worktree, and ensures the selected primary runtime. TUI mode attaches terminal access; headless mode remains tmux-independent. JSON never attaches. Starting an existing item does not send a message unless --refresh advances its base.",
			"To create and start an item, use wi new --title TEXT --start.",
			"--refresh synchronizes the resolved upstream where possible and fast-forwards an absent branch or one still at its created-from commit. It refuses own commits or an unrelated upstream history. History records the actual start; the agent receives both commits and the distance.",
		},
		Options: []helpOption{
			{"--agent-mode <tui|headless>", "Start native TUI (default) or headless mode (default for an item's agent)."},
			{"--model <model>", "Save the item's model before starting, as wi agent settings set model=MODEL does."},
			{"--reasoning <level>", "Save the item's reasoning level before starting."},
			{"--force", "Override the deep-work active limit."},
			{"--skip-setup", "Start the agent without setting up a new checkout claim."},
			{"--prompt-template NAME", "Render and send the body with item.* variables; does not change existing item settings."},
			{"--var KEY=VALUE", "Custom template variable; repeatable."},
			{"--refresh", "Fast-forward an unmodified item branch to its current upstream before starting."},
			{"--place PROFILE", "Select a placement profile when starting."},
		},
		Examples: []string{`wi start auth-race`, `wi start --agent-mode headless audit`, `wi start --reasoning high auth-race`},
	},
	"switch": {
		Summary: "Select and switch to a work item",
		Usage: []string{
			"wi switch [--no-agent] [--no-preview] [--label <rule>]...",
			"wi switch [--take] [--item <selector>] <item>",
			"wi switch [--take] --current",
		},
		Description: []string{
			"Without an item, opens an interactive fzf picker over active and backlog items using the same actionability projection and label rules as wi list. Backlog items appear last in a distinct color. The picker initially selects the current item when present; changing the filter resets the cursor to the first match. Rows show status, title, then repository. Status and repository widths use the longest values in the full snapshot and stay fixed while filtering. The title uses the remaining list-pane width and truncates at the end, adapting on resize or preview toggles. Full titles remain searchable; slugs are available in the details preview. The preview uses 40% of the width on wide terminals and moves below the list on narrow terminals; Alt-P hides or shows it. Selecting a backlog item starts it; selecting an active item is state-neutral before entering its TUI, including a waiting one. The daemon refreshes native activity before capturing candidates; the open picker is an explicitly marked frozen snapshot and can be reopened to refresh. A tmux key binding can host the complete operation in a popup so startup prompts and errors remain visible.",
			"With an explicit item, or with --current, performs the existing state-neutral switch directly: enter a verified existing TUI terminal even when its checkout needs repair, otherwise ensure the worktree, primary TUI runtime, and tmux access, then attach or switch the client. JSON requires an explicit item or --current and never attaches.",
			"Each agent has one controller and any number of observers. Switching takes control when nobody else holds it, replacing an idle headless runtime with a TUI on the same conversation. When a web client controls the agent, switch enters the TUI read-only: tmux pane input stays disabled. --take displaces the other controller, aborting a turn in flight and restarting a headless runtime as a TUI. Switching marks the conversation read.",
		},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly instead of opening the picker."},
			{"--current", "Use implicit WI_ID, tmux, or checkout resolution instead of opening the picker."},
			{"--take", "Take control from another client; aborts a turn in flight and replaces a headless runtime."},
			{"--no-agent", "In picker mode, skip live agent/worktree inspection."},
			{"--no-preview", "In picker mode, disable the durable-details and observed-status preview pane."},
			{"--label <rule>", "In picker mode, apply the same repeatable label rules as wi list."},
		},
		Environment: []helpOption{
			{"WI_FZF", "Override the fzf-compatible picker executable."},
			{"WI_LIST_LABELS", "Comma-separated label rules overlaid on config."},
		},
		Examples: []string{`wi switch`, `wi switch agent-context`, `wi switch --current`, `wi switch --take auth`, `wi switch --label +backend --label -blocked`},
	},
	"review": {
		Summary: "Inspect and capture retained code revisions",
		Usage: []string{
			"wi review [status|revisions] [--item ITEM] [--json]", "wi review checkpoint [--item ITEM] [--capture-id ID]",
			"wi review diff [FROM] [TO] [--patch|--stat] [--path PATH]", "wi review threads [--unresolved] [--json]", "wi review thread tN [--json]",
			"wi review comment --revision rN [-m TEXT] [--path PATH --line N]", "wi review drafts [--json]", "wi review publish --revision rN --drafts d1,d2 --verdict approve|request-changes|withdraw-approval [--summary TEXT]",
			"wi review reply --revision rN [--thread tN -m TEXT --addressed | --stdin]", "wi review reply --capture --stdin [--operation-id ID]",
			"wi review resolve|reopen|withdraw tN [--revision rN] [--verdict KIND --summary TEXT]", "wi review capture-status [--json]",
			"wi review verdict rN [--json]", "wi review approve|request-changes|withdraw-approval rN [-m TEXT]", "wi review notify qN [--operation-id ID]",
		},
		Description: []string{
			"Revisions, drafts, threads, rounds, verdicts, merge requests and merge records belong to the item and live in coordinator records. Git stores only immutable code snapshots under private create-only refs. A revision's base is the merge base of its HEAD and the item's upstream. Capture preserves HEAD, branches, index and stash. Historical reads do not need a checkout. Exclusions are visible and never prevent approval.",
			"Comments save durable drafts. Publish exact draft identities and a verdict as one round on the same revision; --summary supplies the verdict message. Every round carries a verdict. Verdicts need message access, and the item's own agent neither gives them nor publishes rounds on its work: it replies to the threads. Use wi merge --request or --withdraw for merge requests. Publishing sends the verdict's notice to the author's agent. Use wi review notify qN to send a running agent a reminder of a round. Agent replies record evidence and never resolve reviewer concerns. reply --capture records a new snapshot and the whole reply batch together. Exact successful operation retries return the original result without capturing newer files.",
			"Verdicts never block closing, nor an ordinary wi merge; wi merge --approved refuses to merge a revision without its approvals. A capture whose files and exclusions match the latest revision takes no new one: it names that revision, and a settled turn that changed nothing records nothing. A revision holding the latest revision's change rebased onto a newer base, which replaying it there cleanly reproduces, receives its reviewers' standing verdicts, each naming the revision it was given on. wi show and wi list show where review stands. Captures record the actual claimed checkout branch or detached HEAD; item identity and ordinary merge source semantics are unchanged.",
		},
	},
	"workspace": {
		Summary:     "Inspect and manage the repository worktree",
		Usage:       []string{"wi workspace <status|ensure|setup|release|shell|commit> [options] [item]"},
		Description: []string{"This core area owns only repository checkout claims and materialization. Tmux access and agent runtimes are separate resources."},
		SeeAlso:     []string{"workspace status", "workspace ensure", "workspace setup", "workspace release", "workspace shell", "workspace commit", "terminal", "agent runtime"},
	},
	"workspace commit": {
		Summary: "Commit the checkout's changes to the item's branch",
		Usage:   []string{"wi workspace commit [--message <text>] [--amend] [--item <selector>] [item]"},
		Description: []string{
			"Commits every uncommitted change in the item's checkout to its branch, as one commit with the given message (by default, one saying wi kept the changes). Unchanged copies of attachments are removed instead. With nothing to commit it does nothing.",
			"--amend folds the changes into the branch's last commit instead, keeping its message unless --message rewords it; with a message it rewords even with no changes. Only the item's own commits are amended: a last commit its upstream already has, such as the one it started from, is refused.",
			"An idle agent keeps running; a busy one refuses the command until its turn ends. Needs write access on the item.",
		},
		Options:  []helpOption{{"--message, -m <text>", "The commit message."}, {"--amend", "Fold the changes into the last commit."}, {"--item <selector>", "Select an item explicitly."}},
		Examples: []string{"wi workspace commit -m 'Handle empty input'", "wi workspace commit --amend", "wi workspace commit --amend -m 'Handle empty and missing input'"},
		SeeAlso:  []string{"workspace status", "merge"},
	},
	"workspace setup": {
		Summary: "Set the item's checkout up again",
		Usage:   []string{"wi workspace setup [--item <selector>] [item]"},
		Description: []string{
			"Every new checkout claim is set up before an agent starts in it: the repository files are copied in, then the setup command runs in the checkout. The command is plugins.setup.run, or the [workspace.setup] run command declared in the repository's .config/wi.toml on its default branch once plugins.setup.trust is always. It runs with /bin/sh, without the direnv environment, with WI_ID, WI_WORKTREE, WI_REPOSITORY_ID, WI_SLOT, WI_SLOT_REUSED and WI_FILES, a private copy of the repository files that lives for the run. Its output goes to a log under XDG state.",
			"If setup fails, the item stays active with its checkout claimed and no agent starts. This plumbing command requires an active item with an existing checkout claim; use workspace ensure to claim one first. It reruns setup and it refuses while an agent runs in the checkout. wi start, resume and reopen accept --skip-setup to start the agent without setting up a new claim.",
		},
		Options:  []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples: []string{"wi workspace setup", "wi repo settings set biskoui plugins.setup.run 'cp \"$WI_FILES/.env\" .env && npm install'"},
		SeeAlso:  []string{"repo files", "workspace status"},
	},
	"workspace status": {
		Summary:     "Inspect worktree and Git condition",
		Usage:       []string{"wi workspace status [--item <selector>] [item]"},
		Description: []string{"Reports the derived worktree condition and reason, expected/current branch, created-from/current HEAD, and dirty state without inspecting terminal or agent resources."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"workspace ensure": {
		Summary:     "Materialize the repository worktree",
		Usage:       []string{"wi workspace ensure [--item <selector>] [item]"},
		Description: []string{"Ensures only the checkout/worktree. It does not create tmux or a conversation. Lifecycle state is unchanged."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"workspace shell": {
		Summary:     "Open a shell in the item's slot",
		Usage:       []string{"wi workspace shell [--item <selector>] [item]"},
		Description: []string{"Opens a login shell in the item's checkout through the API: the daemon holds the shell's terminal and this command relays its input, output and size. In a slot that encloses its processes (a sandbox, a container or a VM) the shell runs there, with the slot's limits; otherwise it is your own shell on the host, with the daemon's environment. Either way it has no wi credential. Needs write access on the item. Exits non-zero when the shell does."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
		SeeAlso:     []string{"workspace", "terminal"},
	},
	"workspace release": {
		Summary:     "Release a clean repository worktree",
		Usage:       []string{"wi workspace release [--item <selector>] [--destroy] [item]"},
		Description: []string{"Releases only the workspace claim. Managed slots are retained for reuse: the next claim of a slot resets it and removes everything Git does not track, ignored files included, but the paths listed under [workspace] keep in the repository's .config/wi.toml on its integration branch, then moves it to its item's branch, and reports what it removed. Active agent runtimes and terminal sessions must be stopped explicitly first. A checkout with uncommitted changes is refused, unless --destroy is given."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--destroy", "Commit uncommitted changes to the item's branch (exported from a clone), then destroy the slot instead of keeping it warm: a worktree with its kept paths, a sandbox's directory and home, a container or VM with its filesystem. The item gets a new slot at its next claim. Use it when the slot went bad, or must not serve another item."},
		},
	},
	"terminal": {
		Summary:     "Manage optional terminal access",
		Usage:       []string{"wi terminal <status|ensure|enter|close> [options] [item]"},
		Description: []string{"Uses the agent API for status, TUI startup and stop. Ensure or enter can activate and materialize an item through StartItem; close stops its agent. The CLI only attaches or switches using the terminal target returned by GetAgent."},
		SeeAlso:     []string{"terminal status", "terminal ensure", "terminal enter", "terminal close", "workspace"},
	},
	"terminal status": {Summary: "Inspect optional terminal access", Usage: []string{"wi terminal status [--item <selector>] [item]"}, Options: []helpOption{{"--item <selector>", "Select an item explicitly."}}},
	"terminal ensure": {Summary: "Ensure optional terminal access", Usage: []string{"wi terminal ensure [--item <selector>] [item]"}, Description: []string{"Ensures a TUI agent through the lifecycle API without attaching; may activate the item and set up its checkout."}, Options: []helpOption{{"--item <selector>", "Select an item explicitly."}}},
	"terminal enter":  {Summary: "Enter optional terminal access", Usage: []string{"wi terminal enter [--item <selector>] [item]"}, Description: []string{"Ensures a TUI agent through the API and enters the target from GetAgent when interactive. JSON never attaches."}, Options: []helpOption{{"--item <selector>", "Select an item explicitly."}}},
	"terminal close":  {Summary: "Close optional terminal access", Usage: []string{"wi terminal close [--item <selector>] [item]"}, Description: []string{"Stops the agent through AgentService.StopAgent; busy agents require --force."}, Options: []helpOption{{"--item <selector>", "Select an item explicitly."}}},
	"next": {
		Summary: "Switch to the next item in the NEEDS ATTENTION ring",
		Usage:   []string{"wi next [--label <rule>]..."},
		Description: []string{
			"Reads the daemon's attention-ordered list with config list.labels, WI_LIST_LABELS and command-line label rules. It ranks the daemon's current observations, which it refreshes in the background (agents every 2 seconds, worktrees every 10); --inspect waits for a live inspection first. Selects the current item's successor, wrapping at the end; if the current item is outside the ring, selects the first candidate.",
			"Ensures the selected item's TUI through the API, obtains its terminal target from GetAgent, and enters it when interactive. Marks the entered conversation read and the item left read unless it was explicitly marked unread. --json returns API data without attaching.",
		},
		Options:     []helpOption{{"--label <rule>", "Apply the same additive label rules as wi list."}, {"--inspect", "Inspect agents, terminals and worktrees before ranking, as wi list --inspect does."}},
		Environment: []helpOption{{"WI_LIST_LABELS", "Comma-separated rules overlaid on config."}, {"WI_TMUX_CLIENT", "Originating tmux client to switch explicitly."}},
		Examples:    []string{"wi next", "wi next --label +backend --label -blocked"},
	},
	"web": {
		Summary:     "Serve a local work list and primary-agent chat",
		Usage:       []string{"wi web [--port PORT | --socket PATH] [--access-url ORIGIN] [--identity-header NAME]"},
		Description: []string{"There is no sign-in: whoever reaches the server controls your agents. It binds only to loopback or to an owner-only Unix socket; to reach it from other devices, put an authenticating proxy such as Tailscale Serve or Cloudflare Tunnel in front of it. Host and Origin checks keep other websites from acting through your browser. Existing chat never starts or replaces an owner. New saves and starts headless work in the background. Close runs safety checks without force. Stopping the server leaves primary agents running."},
		Options: []helpOption{
			{Flag: "--port PORT", Text: "Bind 127.0.0.1 on this port; default chooses an available port. Any process on this machine can connect"},
			{Flag: "--socket PATH", Text: "Serve on this Unix socket instead, so only your user and a proxy running as root or as you can connect. Requires --access-url"},
			{Flag: "--access-url ORIGIN", Text: "The exact http:// or https:// origin the proxy serves to browsers; requests for any other host are refused"},
			{Flag: "--identity-header NAME", Text: "Refuse requests without this header, set by the proxy to the signed-in user (Tailscale-User-Login, Cf-Access-Authenticated-User-Email), and name control leases after it. Trust it only when nothing but the proxy reaches the server"},
		},
		SeeAlso: []string{"list", "new", "repo", "close"},
	},
	"resume": {
		Summary:     "Ensure an active item's agent runtime",
		Usage:       []string{"wi resume [--item <selector>] [--agent-mode <tui|headless>] [--skip-setup] [item]"},
		Description: []string{"Ensures the selected primary-agent runtime of an active item like wi start, without changing lifecycle state or waiting. Backlog items must use wi start. JSON output never attaches."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--agent-mode <tui|headless>", "Start native TUI (default) or headless mode (default for an item's agent)."},
			{"--skip-setup", "Start the agent without setting up a new checkout claim."},
		},
		Examples: []string{`wi resume`, `wi resume --item auth`},
	},
	"reopen": {
		Summary: "Reopen a closed work item",
		Usage:   []string{"wi reopen [--backlog] [--agent-mode <tui|headless>] [--model <model>] [--reasoning <level>] [--force] [--skip-setup] [--item <item-id>] [item-id]"},
		Description: []string{
			"Returns a closed item to work: it keeps its ID, branch, conversation and history, clears its resolution, gets a fresh active slug, and starts as wi start does, materializing the worktree and resuming the conversation. TUI mode attaches terminal access; JSON never attaches.",
			"With --backlog the item only returns to the backlog, without workspace or agent resources; start it later with wi start <slug>. If starting fails, the item stays reopened in the backlog and the error names its slug.",
			"Closed items have no active slug, so select one by ID or ID prefix; wi list --closed --ids lists them.",
		},
		Options: []helpOption{
			{"--backlog", "Return the item to the backlog without starting it."},
			{"--agent-mode <tui|headless>", "Start native TUI (default) or headless mode (default for an item's agent)."},
			{"--model <model>", "Save the item's model before starting."},
			{"--reasoning <level>", "Save the item's reasoning level before starting."},
			{"--force", "Override the deep-work active limit."},
			{"--skip-setup", "Start the agent without setting up a new checkout claim."},
			{"--item <item-id>", "Select the item explicitly."},
		},
		Examples: []string{`wi reopen 01M5VPF`, `wi reopen --agent-mode headless 01M5VPF`, `wi reopen --backlog 01M5VPF`},
	},
	"move": {
		Summary: "Move an item to another placement",
		Usage:   []string{"wi move --place <profile> [--item <selector>] [--force] [item]"},
		Description: []string{
			"Moves an item, started or not, to another placement profile: from a worktree on this machine to a container or a remote machine, or back. Its idle agent stops, its slot is released, a slot on the new placement is claimed and set up, and the agent resumes the same conversation there, in the mode it had. The item's branch and its uncommitted changes go along; ignored files, such as build outputs and dependencies, do not, and what was staged comes back unstaged.",
			"The account of the item's agent needs a login on the new placement (wi account login). A move that fails once the item left its slot loses nothing: wi resume tries the new placement again, and wi move goes back. If the uncommitted changes no longer apply to the branch, they are kept in the store and a warning names the commit.",
		},
		Options: []helpOption{
			{"--place <profile>", "The placement profile to move to; see wi placement."},
			{"--item <selector>", "Select an item explicitly."},
			{"--force", "Abort a busy agent's turn. A container, VM or remote slot that cannot be reached is left for collection, and the item takes along its work as of the slot's last export."},
			{"--confirm-attached-terminal", "Acknowledge disconnecting clients attached to the agent's terminal."},
		},
		Examples: []string{"wi move --place box add-api-retries", "wi move --place local add-api-retries"},
		SeeAlso:  []string{"placement", "start", "workspace"},
	},
	"shelve": {
		Summary:     "Return active work to backlog",
		Usage:       []string{"wi shelve [--item <selector>] [--force] [--destroy] [item]"},
		Description: []string{"Transitions active -> backlog after stopping an idle agent and cleaning up its terminal and worktree, like close. A busy agent refuses unless --force aborts its turn. Blockers are kept; dirty or branch-mismatched worktrees remain protected."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--force", "Abort a busy agent, and allow the state transition while retaining an unclosable current terminal."},
			{"--destroy", "Commit uncommitted changes to the item's branch, then destroy the slot instead of keeping it warm for another item; see wi workspace release --destroy."},
		},
	},
	"close": {
		Summary: "Close a work item with a resolution",
		Usage:   []string{"wi close [--resolution completed|abandoned|superseded] [--item <selector>] [--force] [--commit-changes] [--destroy] [item]"},
		Description: []string{
			"Gracefully stops an idle agent runtime, waits for it to exit, closes terminal access, releases the clean workspace claim, then closes the item, records its resolution, clears its blockers, and clears its active slug. Whether the work was completed is the resolution, independent of closing. Busy runtimes require --force, which aborts before shutdown. Items waiting on this one stop waiting on it; the daemon records this item's resolution in their history.",
			"To go back to a closed item, run `wi reopen <item-id>`.",
		},
		Options: []helpOption{
			{"--resolution <name>", "completed (default), abandoned, or superseded."},
			{"--item <selector>", "Select an item explicitly."},
			{"--force", "Abort a busy runtime before shutdown and allow closing while retaining an unclosable current terminal. A clone slot that cannot be reached or checked is released without it: one export is tried, the refs of its last export stay in the store, and the slot is left for collection."},
			{"--commit-changes", "Instead of refusing a checkout with uncommitted changes, commit them to the item's branch after the agent stops. Reopening the item finds them there."},
			{"--destroy", "Commit uncommitted changes as --commit-changes does, then destroy the slot instead of keeping it warm for another item; see wi workspace release --destroy."},
		},
		Examples: []string{`wi close add-api-retries`, `wi close --resolution abandoned spike`, `wi reopen 01KZ39T`},
	},
	"pick": {
		Summary:     "Choose an item in the picker and print its ID",
		Usage:       []string{"wi pick [--exclude-current] [--no-agent] [--no-preview] [--label <rule>]..."},
		Description: []string{"Opens the same fzf picker as wi switch, without switching or starting anything, and prints the chosen item's ID for scripts and key bindings. JSON output adds the slug and title. Cancelling exits with an error."},
		Options: []helpOption{
			{"--exclude-current", "Leave out the current item."},
			{"--no-agent", "Skip live agent/worktree inspection."},
			{"--no-preview", "Disable the details preview."},
			{"--label <rule>", "Apply the same repeatable label rules as wi list."},
		},
		Examples: []string{`wi wait --on "$(wi pick --exclude-current)"`},
	},
	"plugin": {
		Summary: "List and run optional plugins",
		Usage:   []string{"wi plugin list [--show-sensitive]", "wi plugin run <name>", "wi plugin skill <name>"},
		Description: []string{
			"Native preparation hooks and executable plugins share one catalog and option registry. Each [plugins.NAME] table holds installation fields (enabled, an optional command override, and a third-party manifest path) next to the plugin's registered options, which supply global defaults; wi repo settings stores repository overrides as plugins.NAME.OPTION. Plugins are fully trusted operator code.",
			"Only declared commands are dispatched, without shadowing built-ins. Jobs resolve fresh repository settings and use normal Wi CLI/API calls. GitHub checks external blockers tagged github.pr; its interval_seconds defaults to 300, bounded to 30 through 86400, and ignore_authors is repository-scoped.",
			"wi plugin skill reads bounded static assets without launching code. wi plugin list includes native and executable entries, redacts sensitive values and executable commands, and accepts --show-sensitive. wi plugin run executes declared jobs even while disabled, but is rejected on the restricted agent endpoint. Explicit endpoint routing is preserved.",
		},
		Examples: []string{`wi plugin list`, `wi plugin run github`, `wi plugin skill github`, `wi github wait https://github.com/acme/api/pull/42`, `wi github wait acme/api#42 --item auth`},
	},
	"agent": {
		Summary:     "Inspect, run, monitor, and communicate with the primary agent",
		Usage:       []string{"wi agent <status|control|answer|runtime|monitor|settings|profile> [options]"},
		Description: []string{"Agent commands derive status from runtime events and expose direct runtime control."},
		SeeAlso:     []string{"agent status", "agent control", "agent answer", "agent runtime", "agent monitor", "agent settings", "agent profile"},
	},
	"agent answer": {
		Summary: "Show or answer the question the agent waits on",
		Usage:   []string{"wi agent answer [--item <selector>]", "wi agent answer [--item <selector>] ANSWER..."},
		Description: []string{
			"When the agent asks a question (Claude's AskUserQuestion), or headless Claude holds a tool call for approval, its turn waits for the answer; an approval is answered Allow or Deny, and only by a person. Without answers, the command shows the questions and their options. With one ANSWER per question, in order, it answers them as if answered in the agent's own interface: an option number or label, several separated by commas for a question that allows several, or your own text.",
			"A headless agent waits for the answer from wi. A TUI agent waits for it too while no terminal is attached; once one is, Claude shows its own dialog there and the question is answered in the terminal. Answering takes control of the agent when nobody holds it, like sending a message.",
		},
		Options:  []helpOption{{"--item <selector>", "Select an item explicitly."}},
		Examples: []string{`wi agent answer`, `wi agent answer 2`, `wi agent answer "Blue" "1,3"`, `wi agent answer "Use the existing table"`},
	},
	"agent profile": {
		Summary: "Manage agent profiles, or move an item to another",
		Usage: []string{
			"wi agent profile list",
			"wi agent profile add NAME --driver DRIVER [--label LABEL] [--account PROVIDER/NAME] [KEY=VALUE...]",
			"wi agent profile edit NAME [--label LABEL] [KEY=VALUE...]",
			"wi agent profile remove NAME",
			"wi agent profile default NAME",
			"wi agent profile title-model [DRIVER [model=MODEL] [reasoning=LEVEL] | --clear]",
			"wi agent profile set [--item <selector>] PROFILE [NAME=VALUE...]",
		},
		Description: []string{
			"An agent profile names a coding agent setup: a driver (pi, claude, antigravity or codex) and the settings it launches with, such as executable, model, reasoning, and Pi's extensions. Profiles are kept by the daemon, not in config.toml, and the web Settings → Agents page edits the same list. When there are none, the first wi command adds one for each agent its drivers find installed, Pi's first, which becomes the default. New items use the default profile unless created with --agent. A profile may name a provider account (--account claude/second, see wi account), whose credential on the item's placement its agents use; without one, agents log in on their own. Profiles hold no credentials.",
			"KEY=VALUE sets a driver setting and KEY= removes it; the driver validates the settings before they are saved, and executable must be an absolute path to an executable file. A removed profile's items keep its name and ask to move when they next start. The default profile cannot be removed while another exists.",
			"title-model shows or sets the model that writes item titles, whatever agent an item uses. It is a bare model call through the driver's tool: one prompt, no tools, workspace or conversation. The driver runs with the settings of a profile that uses it, so its executable applies; model and reasoning take the driver's defaults when left out. Without a title model, titles use the default profile's model, and when no model answers, an item takes its description's first line as title.",
			"set moves an item to another profile: when its profile was removed or renamed, or to run its conversation with another profile of the same driver, such as another account. The conversation belongs to its driver, so only a profile of that driver can take it over; before the item has a conversation, any profile can. No agent may be running for the item. NAME=VALUE changes the item's model or reasoning in the same step, as wi agent settings set does; an empty VALUE resets one to the profile.",
		},
		Options:  []helpOption{{"--driver DRIVER", "With add: the driver, pi, claude, antigravity or codex."}, {"--label LABEL", "The name shown for the profile."}, {"--account PROVIDER/NAME", "With add or put: the provider account its agents use."}, {"--item <selector>", "With set: select an item explicitly."}, {"--clear", "With title-model: titles use the default profile's model again."}},
		Examples: []string{`wi agent profile list`, `wi agent profile add pi-work --driver pi --label "Pi (work)" executable=/usr/local/bin/pi model=anthropic/claude-sonnet`, `wi agent profile default pi-work`, `wi agent profile title-model claude model=haiku reasoning=low`, `wi agent profile set --item auth claude model=`},
	},
	"agent settings": {
		Summary: "Show or change an item's model and reasoning level",
		Usage:   []string{"wi agent settings [show] [--item <selector>]", "wi agent settings set [--item <selector>] [--restart] NAME=VALUE..."},
		Description: []string{
			"An item sets two things: model, and reasoning, one of off, minimal, low, medium, high, xhigh, or max. Each driver maps reasoning onto its backend (Pi's thinking level, Claude's effort) and accepts a subset of levels. An item's own values override its profile for every runtime that starts or resumes its conversation; an empty VALUE resets one to the profile.",
			"show lists the effective values, where each comes from, the driver's available models and reasoning levels, and which settings the running agent can change live.",
			"set validates the settings with the driver and saves them. A running agent changes them live when its runtime supports it (Pi in both modes, Claude headless); otherwise they apply when it next starts, or now with --restart, which resumes the same conversation in the same mode. A busy agent is not restarted. Changing a running agent needs control, like sending a message.",
		},
		Options:  []helpOption{{"--item <selector>", "Select an item explicitly."}, {"--restart", "Restart a runtime that cannot apply a change live."}},
		Examples: []string{`wi agent settings`, `wi agent settings set model=openai-codex/gpt-6-sol reasoning=high`, `wi agent settings set --item auth --restart model=sonnet reasoning=xhigh`, `wi agent settings set reasoning=`},
	},
	"agent status": {
		Summary:     "Inspect derived agent and worktree status",
		Usage:       []string{"wi agent status [--item <selector>] [--stale-after <duration>] [item]", "wi agent status --all [--stale-after <duration>]"},
		Description: []string{"Shows busy, idle, or problem for one selected primary agent, separately from absent, clean, changed, or problem worktree status. --all explicitly returns the active-item overview, keeping JSON result shapes predictable."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--all", "Show the active-item agent overview instead of one item."},
			{"--stale-after <duration>", "Treat old incomplete activity as a problem (default 10m)."},
		},
	},
	"agent control": {
		Summary:     "Take, release or use control of an item's agent",
		Usage:       []string{"wi agent control <status|take|release|abort|shutdown> [--item <selector>] [--confirm] [--plan-token <token>]"},
		Description: []string{"Control decides which client may send input. take acquires it, confirming a takeover with --confirm; release gives it back; abort stops the current turn; shutdown asks the runtime to stop. To send a message, use wi send."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}, {"--confirm", "Confirm taking control from another client."}},
		SeeAlso:     []string{"send"},
	},
	"agent control abort": {
		Summary: "Abort current agent work",
		Usage:   []string{"wi agent control abort [--item <selector>]"},
		Options: []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"agent control shutdown": {
		Summary:     "Request low-level runtime shutdown",
		Usage:       []string{"wi agent control shutdown [--item <selector>]"},
		Description: []string{"Prefer `wi agent runtime stop`, which performs busy-state safety checks before using this primitive."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"agent runtime": {
		Summary:     "Inspect or ensure the primary agent runtime",
		Usage:       []string{"wi agent runtime <status|ensure|stop> [options] [item]"},
		Description: []string{"A work item has one durable primary conversation and at most one active runtime owner. Drivers advertise TUI and headless capabilities; every runtime holds the same primary-conversation lock."},
		SeeAlso:     []string{"agent runtime status", "agent runtime ensure", "agent runtime stop", "agent monitor"},
	},
	"agent runtime status": {
		Summary: "Inspect runtime mode, process ownership, and capabilities",
		Usage:   []string{"wi agent runtime status [--item <selector>] [item]"},
		Options: []helpOption{{"--item <selector>", "Select an item explicitly."}},
	},
	"agent runtime ensure": {
		Summary:     "Ensure a TUI or headless headless runtime",
		Usage:       []string{"wi agent runtime ensure --mode <tui|headless> [--item <selector>] [item]"},
		Description: []string{"TUI mode runs native inside tmux. Headless mode runs headlessly without creating a tmux session. A different live mode must be stopped before handoff."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--mode <tui|headless>", "Select native TUI or headless Headless mode."},
		},
	},
	"agent runtime stop": {
		Summary:     "Request graceful runtime shutdown",
		Usage:       []string{"wi agent runtime stop [--item <selector>] [--force] [item]"},
		Description: []string{"Sends shutdown through socket control. Busy runtimes are refused unless --force first requests an abort. If socket control fails, --force may signal the process group only when its recorded start time and group identity still match. Runtime handoff is safe after the owner exits."},
		Options: []helpOption{
			{"--item <selector>", "Select an item explicitly."},
			{"--force", "Abort before shutdown and terminate the verified process group if socket control fails."},
		},
	},
	"agent monitor": {
		Summary:     "Follow live agent content",
		Usage:       []string{"wi agent monitor [--item <selector>] [--limit N] [item]"},
		Description: []string{"Streams live message text, reasoning, tool calls and activity. The first message is a snapshot. Interrupting the stream does not stop the agent. With --json it prints one event per line. The positional selector and --item are alternatives. --limit bounds received live events, including the initial snapshot; it defaults to 50, and zero follows indefinitely. Durable invalidation is available through the API change feed."},
		Options:     []helpOption{{"--item <selector>", "Select an item explicitly."}, {"--limit N", "Maximum live events; default 50, zero follows indefinitely."}},
		Examples:    []string{"wi agent monitor auth --limit 1"},
	},
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "wi - durable local AI-assisted development work items")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  wi [--json] <command> [options]")
	fmt.Fprintln(w, "  wi help [command [subcommand]]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Work:")
	printCommandRows(w, [][2]string{{"new", "Create a work item"}, {"list", "List work"}, {"web", "Open local browser access"}, {"show", "Show an item"}, {"search", "Find items by text"}, {"start", "Start backlog work"}, {"switch", "Open active work"}, {"next", "Open the next item needing attention"}, {"resume", "Ensure an active item's agent"}, {"wait", "Make an item wait"}, {"pick", "Choose an item and print its ID"}, {"blocker", "Edit an item's blockers"}, {"move", "Move an item to another placement"}, {"shelve", "Return active work to backlog"}, {"close", "Close work with a resolution"}, {"reopen", "Reopen closed work"}})
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Metadata and history:")
	printCommandRows(w, [][2]string{{"state", "Inspect or set lifecycle state"}, {"edit", "Edit title, description, labels, and deep work"}, {"events", "Show item history"}, {"send", "Say something to an item's agent"}, {"auth", "Replace the operator's and wi web's credentials"}, {"access", "Say what items' agents may do to other items"}, {"note", "Add a note to an item's log"}, {"notes", "Show an item's notes"}, {"attach", "Attach a file to an item"}, {"attachments", "List an item's attachments"}, {"attention", "Inspect, defer, or mark attention read"}})
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Agent and checkout:")
	printCommandRows(w, [][2]string{{"review", "Inspect and capture retained code revisions"}, {"workspace", "Inspect or manage the worktree"}, {"terminal", "Inspect or manage tmux access"}, {"agent", "Inspect or control the primary agent"}})
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Administration:")
	printCommandRows(w, [][2]string{{"config", "Inspect global settings"}, {"schedule", "Start new items on a cron schedule"}, {"env", "Manage the variables of items' processes"}, {"secret", "Keep tokens for environments and accounts"}, {"account", "Keep the provider accounts that pay for agents"}, {"usage", "Show quotas, and the tokens and cost of items"}, {"prompt", "Manage prompt templates"}, {"merge", "Request or merge an item's work into its target"}, {"delete", "Delete closed work"}, {"shutdown", "Stop wi processes and terminals"}, {"daemon", "Inspect or control the daemon"}, {"plugin", "List and run optional plugins"}, {"info", "Show resolved paths"}, {"version", "Show version information"}})
	fmt.Fprintln(w)
	fmt.Fprintln(w, "States:")
	fmt.Fprintln(w, "  backlog | active | closed   (waiting active work stays out of the attention queue)")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Item selection:")
	fmt.Fprintln(w, "  Pass --item <selector>, an item argument, or run inside a claimed checkout.")
	fmt.Fprintln(w, "  Selectors may be IDs, active slugs, or unique active-item keywords.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Global options:")
	printOptions(w, []helpOption{{"--json", "Emit API protojson; interactive commands do not attach."}, {"-h, --help", "Show global or command-specific help."}})
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Run 'wi help <command>' for command details.")
}

func printCommandRows(w io.Writer, rows [][2]string) {
	for _, row := range rows {
		fmt.Fprintf(w, "  %-18s %s\n", row[0], row[1])
	}
}

func printHelp(w io.Writer, topic string) bool {
	topic = strings.Join(strings.Fields(topic), " ")
	if topic == "" {
		printUsage(w)
		return true
	}
	doc, ok := helpDocs[topic]
	if !ok {
		return false
	}
	fmt.Fprintf(w, "wi %s - %s\n", topic, doc.Summary)
	if len(doc.Usage) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Usage:")
		for _, usage := range doc.Usage {
			fmt.Fprintf(w, "  %s\n", usage)
		}
	}
	if len(doc.Description) > 0 {
		fmt.Fprintln(w)
		for i, paragraph := range doc.Description {
			if i > 0 {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, paragraph)
		}
	}
	options := append([]helpOption{}, doc.Options...)
	options = append(options,
		helpOption{"--json", "Emit structured JSON (global option)."},
		helpOption{"-h, --help", "Show this help."},
	)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Options:")
	printOptions(w, options)
	if len(doc.Environment) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Environment:")
		printOptions(w, doc.Environment)
	}
	if len(doc.Examples) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Examples:")
		for _, example := range doc.Examples {
			fmt.Fprintf(w, "  %s\n", example)
		}
	}
	if len(doc.SeeAlso) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "See also:")
		for _, related := range doc.SeeAlso {
			fmt.Fprintf(w, "  wi help %s\n", related)
		}
	}
	return true
}

func printOptions(w io.Writer, options []helpOption) {
	width := 0
	for _, option := range options {
		if len(option.Flag) > width {
			width = len(option.Flag)
		}
	}
	for _, option := range options {
		fmt.Fprintf(w, "  %-*s  %s\n", width, option.Flag, option.Text)
	}
}

func requestedHelpTopic(args []string) (string, bool) {
	help := false
	literal := false
	filtered := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--" {
			literal = true
			filtered = append(filtered, arg)
			continue
		}
		if !literal && (arg == "--help" || arg == "-h") {
			help = true
			continue
		}
		filtered = append(filtered, arg)
	}
	if !help {
		return "", false
	}
	if len(filtered) == 0 {
		return "", true
	}
	topic := filtered[0]
	for i := 2; i <= len(filtered); i++ {
		if filtered[i-1] == "--" {
			break
		}
		candidate := strings.Join(filtered[:i], " ")
		if _, ok := helpDocs[candidate]; ok {
			topic = candidate
		}
	}
	return topic, true
}
