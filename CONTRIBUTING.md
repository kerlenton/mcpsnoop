# Contributing to mcpsnoop

[Run the project](#getting-started) · [Check a change](#before-you-open-a-pull-request) · [Release policy](#versioning) · [Report a bug](#reporting-bugs-and-proposing-features)

## Where help is welcome

The priorities are [CI checks](docs/CI.md) on recorded traffic and [OpenTelemetry exports](docs/OPENTELEMETRY.md). Useful additions include new check signals, testable transport rules and closer alignment with the [MCP semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai/tree/main/model/mcp).

Bug fixes are welcome across the project. The terminal UI and `mcpsnoop mock` are feature-complete for now. For changes larger than a bug fix, open an issue and wait for feedback before writing code.

## Getting started

Use Go 1.26 or newer, Git and Make. The action and plugin tests also use Bash and Node.js. CI uses Node.js 22.

```bash
git clone https://github.com/kerlenton/mcpsnoop
cd mcpsnoop
make build
./mcpsnoop demo
```

For real traffic, [wrap a test server](docs/TRY_IT.md) or [run the client matrix](clientmatrix/README.md).

## Before you open a pull request

```bash
make check
```

This checks formatting, vet across platforms, staticcheck, the action scripts, documentation pins, the OpenCode plugin and Go tests with the race detector. Include focused tests for new behavior.

CI also scans the plugin for hardcoded secrets. Use synthetic test data. The scanner can flag quoted strings assigned to names such as `token` or `password`, even in tests. Check the job log for the affected file.

## Code style

- Keep the proxy transparent. Observation must never block, reorder or change proxied bytes.
- Keep correlation in the store and render snapshots in the TUI.
- Prefer modern Go idioms such as `any`, `slices`, `cmp` and built-in `min` and `max`.
- Explain the reasoning behind non-obvious decisions.

## Commits and pull requests

- Open a focused PR against `main`. Describe the behavior and how you tested it.
- Use [Conventional Commits](https://www.conventionalcommits.org) such as `feat:`, `fix:` or `docs:`. Release notes use these subjects.
- Update the relevant [guide](docs/README.md) when behavior changes. Preserve links to existing sections. The landing page links directly to the [CI replay example](docs/CI.md#replay-a-recording-against-every-build).

## Versioning

Use [Semantic Versioning](https://semver.org) with full `vMAJOR.MINOR.PATCH` tags.

| Release line | Policy |
| --- | --- |
| `0.x` | Minor releases may change flags, keys, capture format or the shim protocol. Patches contain fixes and compatible additions. |
| `1.0.0` onward | Major releases can break compatibility, minor releases add features and patches fix bugs. |

Use `-rc.N` for release candidates so Homebrew recognizes them as prereleases. See the [release checklist](RELEASING.md).

## Reporting bugs and proposing features

Open an [issue](https://github.com/kerlenton/mcpsnoop/issues). Include the transport, versions, sanitized server command and smallest useful [reviewed excerpt](docs/REDACTION.md). Press `y` on a frame to copy its JSON.

[Report vulnerabilities privately](SECURITY.md).

## License

By contributing, you agree that your contributions are licensed under the
project's [MIT License](LICENSE).
