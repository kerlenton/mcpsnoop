# Security Policy

## Reporting a vulnerability

[Open a private security advisory](https://github.com/kerlenton/mcpsnoop/security/advisories/new). Please keep details out of public issues until a fix is available. You can expect a response within a few days.

Include the affected version, operating system, transport, reproduction steps and expected impact. Use synthetic examples where possible.

## Supported versions

Security fixes land on the [latest release](https://github.com/kerlenton/mcpsnoop/releases/latest). Check whether the issue still occurs there.

## Handling captures

- Review recordings and exported excerpts for credentials, prompts, tool arguments and results. [Redaction](docs/REDACTION.md) is best effort.
- Only launch servers you trust. Replaying traffic can repeat writes. Use an isolated environment.
- Check the working directory's [`.mcpsnoop.toml`](docs/USING.md#config-file). It can disable tracing or redirect the trace to another path.
