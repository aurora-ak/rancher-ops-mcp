# Contributing

## Branching

- `main`: stable internal releases
- `feature/<short-name>`: feature work
- `fix/<short-name>`: bug fixes

Commit messages follow Conventional Commits, for example
`feat(ops): add bounded namespace search`.

## Development

```bash
make fmt
make vet
make test
make race
```

Use the Go toolchain declared in `go.mod` / `.tool-versions`. Do not connect tests
to a real Rancher environment; use `httptest` or local fakes.

## Safety

- Keep read-only mode enabled by default.
- Never commit tokens, kubeconfigs, private keys, or production logs.
- Do not add a write-capable tool without a plan/apply split, explicit
  confirmation, resource-version checks, audit coverage, and tests.
- Preserve the distinction between `not_found`, `forbidden`, `timeout`, and
  `unavailable`.
- Any new MCP tool must update `docs/04-mcp-tools.md` and include tests.

## Upstream changes

Keep custom code in `internal/` or new `pkg/toolset/ops` packages where possible.
Record upstream baseline changes in `UPSTREAM.md`.
