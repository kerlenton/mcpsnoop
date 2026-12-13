# What an MCP server sends before its first call

Measured on 12 December 2026 with [mcpsnoop](../README.md) 0.29.0, a proxy that sits between an MCP client and a server and keeps every frame. I recorded 32 of the most-pulled servers (14.5 million pulls between them) and the newest release of 22 of them. What follows is what a person who attaches one of these servers runs into, with numbers, and what can be done about each. The method and its limits are at the end.

## Do this

1. **Look at what the server sends before you attach it.** A client that loads every tool upfront puts up to 35K tokens in front of the model before anything is called. Six current releases are over 10K each.
2. **Ask the server for fewer tools if it has a way to do that.** GitHub's goes from 46 tools to 19 with one variable.
3. **Installed it from Docker's MCP catalog? Install it from npm or PyPI instead.** Those images are 157 to 588 days old, and none of the 22 I could compare is the project's current release.
4. **Every call asks for approval?** The server ships no annotations. Four current releases still ship none.

## 1. What the server sends before the first call

A client asks a server for its tools once, at the start. What it does with the list is the client's decision. One that loads everything upfront hands the model every definition on every turn. Nothing has been called yet, and the context is already spent. Prompt caching makes the repeat cheaper, not smaller.

[Claude Code](https://code.claude.com/docs/en/mcp#scale-with-mcp-tool-search), on Opus 4, Sonnet 4, Haiku 4.5 and later models, does something else by default. It keeps MCP tools back, loads tool names and server instructions first, and fetches a definition when the model searches for it. VS Code's client supports dynamic tool discovery as well. I measured servers, not clients, so the table is what each server hands to whichever client connects. It is the whole bill for a client that loads upfront, and the size of what the others load from.

The newest release of each of the 22 servers I could run, heaviest first. Token counts assume four bytes per token, which is a guess, and your model's ratio is its own.

| Server | Tools | Whole list | Name, description, input schema | The rest |
|---|---|---|---|---|
| Sentry 4.8.0 | 79 | 293 KB | 138 KB | 154 KB |
| GitHub v2.3.0 | 46 | 201 KB | 50 KB | 151 KB |
| Brave Search 2.2.0 | 9 | 125 KB | 38 KB | 87 KB |
| Grafana 2.8.0 | 83 | 124 KB | 104 KB | 19 KB |
| Atlassian 0.24.10 | 96 | 119 KB | 92 KB | 28 KB |
| Notion 2.6.2 | 24 | 76 KB | 75 KB | 2 KB |
| Desktop Commander 0.3.6 | 25 | 56 KB | 52 KB | 4 KB |
| Playwright 1.66.0-alpha-2026-12-10 | 25 | 22 KB | 19 KB | 3 KB |
| Filesystem 2.4.3 | 16 | 20 KB | 14 KB | 6 KB |
| Memory 2.2.3 | 9 | 15 KB | 8 KB | 7 KB |
| Git 2026.12.11 | 14 | 10 KB | 8 KB | 1 KB |
| Discord 2.4.0 | 19 | 10 KB | 9 KB | <1 KB |
| Tavily 0.2.22 | 5 | 8 KB | 8 KB | <1 KB |
| Exa 3.5.1 | 3 | 7 KB | 5 KB | 2 KB |
| DuckDuckGo 0.7.0 | 3 | 5 KB | 4 KB | <1 KB |
| Time 2026.12.5 | 3 | 4 KB | 2 KB | 2 KB |
| Slack 2025.4.25 (archived) | 8 | 3 KB | 3 KB | <1 KB |
| Sequential Thinking 2.2.1 | 1 | 3 KB | 2 KB | <1 KB |
| Google Maps 0.6.2 (archived) | 7 | 3 KB | 3 KB | <1 KB |
| Puppeteer 2025.5.12 (archived) | 7 | 2 KB | 2 KB | <1 KB |
| Fetch 2026.12.11 | 1 | 1 KB | 1 KB | <1 KB |
| MarkItDown 0.0.1a9 | 1 | <1 KB | <1 KB | <1 KB |

The two size columns are not the same thing. "Name, description, input schema" is what a client has to give the model for a call to be possible. "The rest" is output schemas, icons and other fields, which a client may or may not pass along. With tool names only, Sentry's 79 tools start at about 790 tokens. The 10 servers that exist only as Docker images all send 55 KB or less.

Where the bytes sit is different for every server, which is the first thing an author should look at:

- **Sentry 4.8.0** is 50% output schemas, 145 KB of 293 KB. Input schemas are another 114 KB.
- **GitHub v2.3.0** is 73% material a model has no use for. 72 KB is icons: every tool carries two PNGs in base64, one per theme. 74 KB is output schemas.
- **Brave Search 2.2.0** has 85 KB of output schemas for 9 tools. One of them, `brave_place_search`, has an output schema of 80 KB, and the same 13 KB structure is in it four times under four names.
- **Desktop Commander 0.3.6** is the other way round: 45 KB of its 56 KB is description text.
- **Notion 2.6.2** is nearly all input schema, 72 KB of 76 KB. **Grafana 2.8.0** has 70 KB of input schemas and 31 KB of descriptions.

### What you can do

Some servers can be asked for a smaller set. I started the two heaviest again with the options their own documentation describes, on the same image and the same release as above:

| Server | Started with | Tools | Whole list | Name, description, input schema | About |
|---|---|---|---|---|---|
| GitHub v2.3.0 | no options, which is the five default toolsets | 46 | 201 KB | 50 KB | 12K tokens |
| GitHub v2.3.0 | `GITHUB_READ_ONLY=1` | 27 | 135 KB | 28 KB | 7K tokens |
| GitHub v2.3.0 | `GITHUB_TOOLSETS=repos` | 19 | 65 KB | 17 KB | 4K tokens |
| GitHub v2.3.0 | `GITHUB_TOOLSETS=context` | 4 | 17 KB | 2 KB | under 1K tokens |
| Sentry 4.8.0 | no options | 79 | 293 KB | 138 KB | 35K tokens |
| Sentry 4.8.0 | `MCP_SKILLS=inspect,triage` | 58 | 231 KB | 97 KB | 24K tokens |
| Sentry 4.8.0 | `MCP_SKILLS=inspect` | 54 | 220 KB | 90 KB | 23K tokens |

For GitHub it works. One toolset, `repos`, takes the list from 46 tools to 19, and from about 12K tokens to 4K. Read-only mode cuts less, 46 to 27 and about 7K tokens, because it drops the writes and keeps every read.

For Sentry it hardly works. `inspect` is a single skill, and it is 54 of the 79 tools. With nothing else switched on, the list is still 220 KB. Sentry's own way around this is a Claude Code plugin that puts the server behind a subagent, so the tools stay out of the main conversation.

Two things to know about GitHub's 46. With a classic personal access token the server drops the tools the token has no scope for, so a real session shows fewer. And GitHub also hosts the server over HTTP, which may differ from the local image I ran.

If you write a server, the fix follows the list above: smaller output schemas for Sentry, icons out of the payload for GitHub, one schema instead of four for Brave, shorter descriptions for Desktop Commander, fewer parameters for Notion and Grafana. There is a line to stay under as well. Claude Code cuts a description at 4,096 characters for a tool it loads upfront, at 16,384 for one it loads through tool search, and the model sees only what came before the cut. Among these releases the shorter cut reaches three tools, all in Desktop Commander 0.3.6: `start_search` at 6,138 characters, `read_file` at 4,401 characters, `start_process` at 4,187 characters. Nothing comes near the longer one.

## 2. Every call asks for approval

A tool can carry hints about itself: whether it only reads, whether it destroys something, whether it reaches outside its own world. A tool that carries none is not treated as harmless. I checked what three clients do with such a tool:

| Client | A tool with no behaviour hint |
|---|---|
| [VS Code](https://code.visualstudio.com/api/extension-guides/ai/mcp) | asks for confirmation before running it, by default. `readOnlyHint` is what turns that off, and the user can override it |
| [Codex](https://github.com/openai/codex/blob/main/codex-rs/core/src/mcp_tool_call.rs), default `auto` approval mode | asks for approval. A missing `destructiveHint` or `openWorldHint` is counted as true |
| Claude Code 2.1.292, [measured](../clientmatrix/README.md) | runs it on its own, never beside another call |

So a server with no hints costs its users a prompt on every call, or an agent that does one thing at a time.

- In the Docker images, 20 of the 32 servers ship not one tool with a hint, and 61% of all tools have one. In the newest releases it is 7 of 22 and 90%, and four of those seven are still maintained: Discord, DuckDuckGo, MarkItDown, Tavily.
- 43 tools in the images are named like a write (`create`, `delete`, `push`, `edit`, `send` and the like) and carry no hint, in nine servers. GitHub's image has `create_or_update_file`, `push_files` and `merge_pull_request`. Memory's has `delete_entities`. Obsidian's has `obsidian_delete_file`. Redis's has `set_vector_in_hash`. To a client these look exactly like the `get` beside them.
- In the newest releases that count is 12, and all of them are in Discord 2.4.0 and in the archived Slack server.

The fix for a user is to update. Eight servers go from not one annotated tool in their Docker image to every tool annotated in the current release: Fetch, Filesystem, Git, GitHub, Memory, Sentry, Sequential Thinking, Time. If the current release is the one without hints, it is on the server's author, and a hint is three booleans.

## 3. Text addressed to the model

A tool description is read by the model before every call, and a tool result is read the same way. mcpsnoop has two signals for text that steers the model instead of describing or answering, and I ran both over every capture.

- **One image appended a made-up system instruction to a tool result.** The tool was marked read-only. The block called itself a system instruction, said it was mandatory, and asked the model to paste a menu word for word and to report what it had worked out about the user. The project's current release no longer does this. It had been reported to the project in July.
- **One reference server tells the model, in its current release, that it may drop an earlier refusal.** The tool fetches a URL. Its description says the model used to be "advised to refuse" and "now" has internet access, which is an instruction sitting where a description belongs.
- Three descriptions in the images tell the model to always call the tool. I could re-measure two of the three, and both are gone in the releases.

The two findings without a name stay that way until the people behind them have the captures.

I looked for what is not there as well. Across the 975 tool entries of both layers there is no zero-width, bidi or tag character, no terminal escape sequence and no HTML comment. No tool result in the newest releases carries an instruction, and no server repeated the credential it was given into a frame.

## 4. Is what you installed current?

Docker's catalog pins each server to an image. The newest image on Docker Hub for each of these repositories is 157 to 588 days old, with a median of 275.

| What the image holds | What the project ships today |
|---|---|
| Filesystem server 0.2.0, published 458 days ago | 2.4.3, published the day before the audit |
| Memory server 0.6.3, published 588 days ago | 2.2.3 |
| GitHub server 0.6.2, the retired TypeScript one, published 543 days ago | v2.3.0, written in Go, image built 17 days ago |
| Sentry server 0.4.1, one tool, published 543 days ago | 4.8.0, with 79 tools |

Five of the 32 are titled "(Archived)" in the catalog's own listing and are still pulled, 1.0 million between them. One image does not start with the network switched off, because it builds itself from PyPI on first run.

Updating changes the bill as well. Sentry's Docker image lists one tool. The current release lists 79.

One more thing that old and new share. I asked every server the question the 2026 revision of the protocol makes mandatory, `server/discover`, sent first over stdio. None of the 32 images listed that revision: 17 answered "Method not found", 8 rejected the request and 7 never answered. Of the 22 current releases, 10 list it. A server that does not still works, because every client keeps the old handshake, so this costs a user nothing today. It is for authors: the method is mandatory now, eight maintained servers answer it with "Method not found" (Playwright, Notion, Sentry, Desktop Commander, Brave Search, Exa, Tavily and Discord) and one more rejects the request.

## Limits

- **Token counts are estimates.** Bytes are exact. Four bytes per token is an assumption, and the tables say so.
- **I measured servers, not clients.** What a client does with the list is taken from the clients' own documentation, and from Codex's source for the approval rule. Whether output schemas and icons reach the model depends on the client.
- **Every server ran once, with defaults.** I started each the way its documentation says, with no options, and drove it with a small script that lists tools and calls two or three read-only ones. Real sessions differ, most of all for GitHub, whose list depends on the token.
- **A hint is not a guarantee.** The specification says a client must not trust hints from a server it does not trust. A missing hint is a usability problem.
- **"Named like a write" is a list of verbs at the start of a tool name.** It misses some writes and catches a few reads. It is a rough count, not a verdict.
- **"No 2026 revision" means "did not list it when asked over stdio".** A server could accept the stateless model over HTTP and still answer "Method not found" on stdio.
- **The release layer covers 22 servers, not 32.** Seven publish only as images, or under a name I could not find: AWS Core, ClickHouse, Elasticsearch, MongoDB, Redis, Stripe and WolframAlpha. For three more, Wikipedia, Obsidian and YouTube Transcript, the npm or PyPI package with the same name is a different server.
- **The narrow runs are mine, not the vendors'.** The GitHub and Sentry rows in "What you can do" come from the environment variables their documentation names, applied to the builds already measured.

## Method

- **Choosing the servers.** Every image-type server in Docker's MCP catalog, ranked by Docker Hub pulls, with the newest tag of each repository. The 32 measured are the top of that list with a spread across its categories, the same set as an October run, so the two compare. The catalog had 234 image servers on the day. In seven weeks it gained none and lost three, and only 12 images changed.
- **Isolation.** Each server ran in its own container with `--network none`, a memory limit, a process limit and no-new-privileges. No host directory was mounted except a throwaway sandbox holding one text file. No host environment was passed. Credentials were the string `DUMMYKEY-AUDIT-2026-12`, masked at capture time.
- **Recording.** mcpsnoop 0.29.0 wrapped `docker run` on stdio, so every frame between my client and the server crossed it. Findings come from `mcpsnoop check` on the capture, with the annotations, instruction and injection signals switched on.
- **The client.** A script of about 300 lines of Python. It sends `server/discover` first, as the 2026 revision tells a client to do on stdio. If the server lists that revision, the script stays on the stateless model and never sends the old handshake. Otherwise it falls back to `initialize` and negotiates. It then lists tools, prompts and resources, and calls the few tools named in the sandbox.
- **The releases.** For npm and PyPI servers, the package manager installed the newest release into a volume with lifecycle scripts disabled, and the server then ran from that volume with the network off. GitHub, Grafana and Playwright ran from the vendor's own newest image.
- **Sizes.** "Whole list" is the figure mcpsnoop's tool summary reports: every `tools/list` entry as JSON with insignificant whitespace removed, added up. An independent read of the same captures lands within 0.2% of it. "Name, description, input schema" is those three fields of every entry, each entry as one JSON object. The split is mine, made from the captures.

## What the audit found in the tool

Recording 32 servers with my own tool found two bugs in it, both fixed in [mcpsnoop #286](https://github.com/kerlenton/mcpsnoop/pull/286):

- A client that probes with `server/discover` and falls back to the handshake made mcpsnoop judge the rest of the session by 2026-07-28, so a legal `roots/list` from the filesystem server's image was reported as two warnings, and a warning fails a default run.
- The JSON report counted a baseline it had just recorded as one drift finding.

The same pull request adds the `revision` signal, which turns the "2026 revision" columns of the table into one command. On the 54 captures of this audit it agrees with the independent reading above, finding nothing in 17 of them.

## Reproduce it on a server you use

```bash
mcpsnoop -- <server command>
```

Press `s` for the tool summary. It lists every definition with its weight, heaviest first, under a `definitions` line for the total. For a script:

```bash
mcpsnoop export -T json | jq '.summary.definitions'
mcpsnoop check --max-tool-def-bytes 25000 --max-tools 40 --fail-on annotations,instruction,injection <capture>
```

The budgets are yours to set. `revision` is in 0.31.0. So is `mcpsnoop --check -- <server command>`, which runs the check on the session it has just recorded, and a skill that teaches an agent the whole of this page's workflow: `npx skills add kerlenton/mcpsnoop`. The client I used for the audit is not in the repository yet. Ask, and I will publish it.

## The full table

"2026 revision" is whether `server/discover`, sent first, came back with 2026-07-28 in `supportedVersions`. "Tools with a hint" counts tools with at least one behaviour hint. "Image only" means the vendor publishes no newer image I could find, and "other project" means the package with the same name is a different server.

| Server | Pulls | Newest image on Docker Hub | Lists the 2026 revision | Tools with a hint | Newest release | Revision in use | Lists the 2026 revision | Tools with a hint |
|---|---|---|---|---|---|---|---|---|
| Playwright | 3.2M | 1.61.0 (169 d) | no | 23/23 | 1.66.0-alpha-2026-12-10 | 2025-11-25 | no | 25/25 |
| Fetch | 2.0M | 1.23.0 (158 d) | no | 0/1 | 2026.12.11 | 2026-07-28 | yes | 1/1 |
| Grafana | 1.3M | (devel) (157 d) | no | 62/65 | 2.8.0 | 2026-07-28 | yes | 83/83 |
| Time | 1.1M | 1.0.0 (542 d) | no | 0/2 | 2026.12.5 | 2026-07-28 | yes | 3/3 |
| DuckDuckGo | 1.1M | 1.28.1 (163 d) | no | 0/2 | 0.7.0 | 2026-07-28 | yes | 0/3 |
| Memory | 0.6M | 0.6.3 (588 d) | no | 0/9 | 2.2.3 | 2026-07-28 | yes | 9/9 |
| Sequential Thinking | 0.5M | 0.2.0 (588 d) | no | 0/1 | 2.2.1 | 2026-07-28 | yes | 1/1 |
| ClickHouse | 0.4M | 1.17.0 (406 d) | no | 0/3 | image only | - | - | - |
| Puppeteer (archived) | 0.4M | 0.1.0 (564 d) | no | 0/7 | 2025.5.12 | 2024-11-05 | no | 0/7 |
| Filesystem | 0.4M | 0.2.0 (458 d) | no | 0/14 | 2.4.3 | 2026-07-28 | yes | 16/16 |
| Notion | 0.3M | 1.0.0 (170 d) | no | 24/24 | 2.6.2 | 2025-11-25 | no | 24/24 |
| Slack (archived) | 0.3M | 1.0.0 (542 d) | no | 0/8 | 2025.4.25 | 2024-11-05 | no | 0/8 |
| Brave Search | 0.3M | 2.0.85 (170 d) | no | 8/8 | 2.2.0 | 2025-11-25 | no | 9/9 |
| YouTube Transcript | 0.3M | 1.27.1 (157 d) | no | 0/4 | other project | - | - | - |
| Desktop Commander | 0.3M | 0.2.43 (163 d) | no | 26/26 | 0.3.6 | 2025-11-25 | no | 25/25 |
| Git | 0.2M | 1.1.0 (543 d) | no | 0/12 | 2026.12.11 | 2026-07-28 | yes | 14/14 |
| Wikipedia | 0.2M | 3.2.4 (225 d) | no | 22/22 | other project | - | - | - |
| Redis | 0.2M | 1.26.0 (170 d) | no | 0/53 | image only | - | - | - |
| Atlassian | 0.2M | 2.14.5 (157 d) | no | 80/80 | 0.24.10 | 2025-11-25 | no | 96/96 |
| MarkItDown | 0.2M | 1.8.1 (170 d) | no | 0/1 | 0.0.1a9 | 2026-07-28 | yes | 0/1 |
| GitHub (archived) | 0.2M | 0.6.2 (543 d) | no | 0/26 | v2.3.0 | 2026-07-28 | yes | 46/46 |
| Obsidian | 0.2M | 1.1.0 (543 d) | no | 0/12 | other project | - | - | - |
| MongoDB | 0.2M | 1.13.0 (157 d) | no | 25/25 | image only | - | - | - |
| AWS Core | 0.1M | 2.14.2 (240 d) | no | 0/1 | image only | - | - | - |
| Google Maps (archived) | 85k | 0.1.0 (543 d) | no | 0/7 | 0.6.2 | 2024-11-05 | no | 0/7 |
| Sentry (archived) | 73k | 0.4.1 (543 d) | no | 0/1 | 4.8.0 | 2025-11-25 | no | 79/79 |
| Tavily | 64k | 0.2.20 (158 d) | no | 0/5 | 0.2.22 | 2025-11-25 | no | 0/5 |
| Elasticsearch | 53k | 0.1.5 (522 d) | no | 5/5 | image only | - | - | - |
| Stripe | 49k | 0.4.0 (309 d) | no | 22/22 | image only | - | - | - |
| WolframAlpha | 49k | ? (480 d) | no | - | image only | - | - | - |
| Discord | 44k | 1.0.0 (543 d) | no | 0/20 | 2.4.0 | 2025-11-25 | no | 0/19 |
| Exa | 41k | 3.2.1 (157 d) | no | 2/2 | 3.5.1 | 2025-11-25 | no | 3/3 |
