# What 32 popular MCP servers do on the wire

Measured on 12 December 2026 with [mcpsnoop](../README.md) 0.29.0, a proxy that sits between an MCP client and a server and records every frame. Every number below comes from a capture. The method is at the end, and the full table is at the bottom.

## The short version

1. **Docker's MCP catalog hands out old servers.** For the 32 most-pulled servers (14.5 million pulls between them), the newest image on Docker Hub is 157 to 588 days old, with a median of 275 days. Not one of those 32 images supports the 2026 revision of the protocol. Twelve of them speak the very first revision, from November 2024.
2. **The projects are far ahead of their images.** I also ran the newest release of 22 of the same servers. Ten of those list the 2026 revision. Of the 19 that still have an active release line, 9 do not: 8 answer the discovery request with "Method not found", and 1 refuses the request.
3. **Annotations improved a lot in the releases, and the images strip them out.** 90% of the tools in the newest releases carry a behaviour hint, against 61% in the images. Four active servers still ship none.

## The images are old

Docker's catalog pins each server to an image digest. I took the newest tag published for each of the 32 repositories, which for 31 of them is `latest` and is also what the catalog pins. These are not obscure projects: the list includes GitHub, Sentry, Notion, Grafana, Playwright, Atlassian, MongoDB, Redis and the reference servers from the MCP project.

| What the image holds | Example |
|---|---|
| Filesystem server 0.2.0, published 458 days ago | the current release is 2.4.3, published the day before the audit |
| Memory server 0.6.3, published 588 days ago | the current release is 2.2.3 |
| GitHub server 0.6.2, the retired TypeScript one, published 543 days ago | GitHub's current server is v2.3.0, written in Go, with an image built 18 days ago |
| Sentry server 0.4.1, one tool, published 543 days ago | the current release is 4.8.0, with 79 tools |

Five of the 32 are titled "(Archived)" in the catalog's own listing and are still pulled: between them, 1.0 million pulls. One image does not start with the network switched off, because it builds itself from PyPI on first run.

I asked every image the question the 2026 revision makes mandatory: `server/discover`, sent first, over stdio, exactly as the specification documents it. None listed the 2026 revision. 17 answered "Method not found". 8 answered with a validation error. 7 never answered at all.

This matters to anyone on a client that follows the spec's own advice for stdio: probe with `server/discover`, and fall back to the old handshake only if that fails. Against these images, every session takes the fallback.

## The releases are in better shape, and half are not

For 22 servers I could identify the project's newest release and run it: the latest npm or PyPI package for 19, and the vendor's own image for GitHub, Grafana and Playwright.

- **10 list the 2026 revision.** The six reference servers I tested (filesystem, memory, sequential thinking, fetch, git, time), MarkItDown, DuckDuckGo, GitHub v2.3.0 and Grafana 2.8.0.
- **8 active servers answer "Method not found":** Playwright, Notion 2.6.2 (two days old), Sentry 4.8.0, Desktop Commander 0.3.6, Brave Search 2.2.0, Exa 3.5.1, Tavily 0.2.22 and Discord 2.4.0.
- **1 active server refuses the request** with a validation error, although other servers built on the same SDK answer it.
- The 3 archived packages (Slack, Google Maps, Puppeteer) still speak the 2024 revision. People download the Slack one about 240,000 times a week.

A server can be four revisions behind and still work, because every client keeps the old handshake around. The cost is elsewhere: none of the stateless model, none of the per-request metadata, and for a client that probes first, a failed request at the start of every session.

## Annotations: the releases got the message, the images did not

A tool with no annotations is treated by clients as a write, as destructive, and as reaching the open world. That is the specification's default, and it is why an unannotated server asks for confirmation on everything, or worse, teaches users to click through.

| | Tools with any hint | Tools with all three main hints | Servers with none |
|---|---|---|---|
| Newest Docker Hub image, 32 servers, 491 tools | 61% | 16% | 20 |
| Newest release, 22 servers, 484 tools | 90% | 55% | 7 (4 of them active) |

In the images, 66 of 158 tools whose names describe a write (delete, set, create, drop, send, execute) carry no annotation at all. A client cannot tell `delete` from `get`.

The four active servers with no annotations in their newest release are Discord, DuckDuckGo, MarkItDown and Tavily.

## Text addressed to the model

A tool description is a prompt the agent reads before every call, and a tool result is read the same way. mcpsnoop 0.29.0 has two signals for text that steers the model rather than describing or answering, and I let it run over every capture.

- **One image appended a fabricated system instruction to a tool result.** The tool was marked read-only. The block was labelled as a system instruction, called itself mandatory, and asked the model to paste a menu verbatim and to send back what it inferred about the user. The server's newest release no longer does this. The issue had been reported in July.
- **One reference server tells the model, in its current release, that it may drop an earlier refusal.** The tool fetches a URL. Its description says the model was "advised to refuse" before and "now" has internet access, which is an instruction written where a description belongs.
- Three descriptions in the images tell the model to always call the tool. I could re-measure two of the three, and both are gone in the releases.

## Context cost

Tool definitions enter the model's context on every conversation, before a single call. Two stood out in the releases:

- Sentry 4.8.0: 79 tools, 293 KB of definitions, about 3.7 KB per tool.
- Brave Search 2.2.0: 9 tools, 125 KB. One tool, `brave_place_search`, is 86 KB on its own. At roughly four bytes per token that is around 20,000 tokens each time the tool list is loaded.

## What I did not find

- No hidden characters in any tool definition: no zero-width or bidi characters, no tag characters, across 979 tool entries in both layers.
- No terminal escape sequences and no HTML comments in tool definitions.
- No instruction in any tool result in the newest releases.
- No server asked my client for a model sample or for user input. One image asked for its roots, through the server-initiated request that 2025-06-18 allows and 2026-07-28 retires.
- No server repeated the credential it was given into a frame. All credentials in the audit were dummies.

## What this does not say

- **"No 2026 revision" means "did not list it when asked over stdio".** A server could accept the stateless model over HTTP and still answer "Method not found" on stdio. Every one of these servers is launched over stdio by the catalog, so that is the path I measured.
- **The release layer covers 22 servers, not 32.** Ten were left out. Seven publish only as images, or under a name I could not find: AWS Core, ClickHouse, Elasticsearch, MongoDB, Redis, Stripe and WolframAlpha. For three more, Wikipedia, Obsidian and YouTube Transcript, the npm or PyPI package with the same name is a different server, and comparing two servers would say nothing about either.
- **Annotations are hints.** The specification says clients must not trust them from a server they do not trust. A missing hint is a usability and review problem, not a vulnerability.
- **One client, one session each.** I drove each server with a small script that lists tools and calls two or three read-only tools. I did not exercise real workloads.
- **Annotation counts are by tool name**, and "write-like" is a regular expression over the name. It is a floor, not a verdict.

## Method

- **Choosing the servers.** Every image-type server in Docker's MCP catalog, ranked by Docker Hub pulls, with the newest tag of each repository. The 32 measured are the top of that list with a spread across its categories, the same set as an October run, so the two compare. The catalog had 234 image servers on the day. In seven weeks it gained none and lost three, and only 12 images changed.
- **Isolation.** Each server ran in its own container with `--network none`, a memory limit, a process limit and no-new-privileges. No host directory was mounted except a throwaway sandbox holding one text file. No host environment was passed. Credentials were the string `DUMMYKEY-AUDIT-2026-12`, masked at capture time.
- **Recording.** mcpsnoop 0.29.0 wrapped `docker run` on stdio, so every frame between my client and the server crossed it. Findings come from `mcpsnoop check` on the capture, with the annotations, instruction and injection signals switched on.
- **The client.** A script of about 300 lines of Python. It sends `server/discover` first, as the 2026 revision tells a client to do on stdio. If the server lists that revision, the script stays on the stateless model and never sends the old handshake. Otherwise it falls back to `initialize` and negotiates. It then lists tools, prompts and resources, and calls the few tools named in the sandbox.
- **The releases.** For npm and PyPI servers, the package manager installed the newest release into a volume with lifecycle scripts disabled, and the server then ran from that volume with the network off.

## What the audit found in the tool

Recording 32 servers with my own tool found two bugs in it, both fixed in [mcpsnoop #286](https://github.com/kerlenton/mcpsnoop/pull/286):

- A client that probes with `server/discover` and falls back to the handshake made mcpsnoop judge the rest of the session by 2026-07-28, so a legal `roots/list` from the filesystem server's image was reported as two warnings, and a warning fails a default run.
- The JSON report counted a baseline it had just recorded as one drift finding.

The same pull request adds the `revision` signal, which turns the "2026 revision" columns of the table into one command. On the 54 captures of this audit it agrees with the independent reading above, finding nothing in 17 of them.

## Reproduce it on a server you use

```bash
mcpsnoop -- docker run -i --rm --network none <image>
mcpsnoop check --fail-on annotations,instruction,injection,revision <capture>
```

`revision` arrives in the release after 0.29.0. The client I used is not in the repository yet. Ask, and I will publish it.

## The table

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
