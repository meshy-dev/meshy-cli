## Summary

<!-- What changes and why, in a few sentences. -->

## How it was tested

<!-- The commands you ran and what they showed. For a change to a command,
     its output before and after. -->

## Checklist

- [ ] `go vet ./...` and `go test ./...` pass, at the root and in `apiv2/`
- [ ] If `spec/` or `overlay/` changed: `go generate ./internal/catalog` was run
- [ ] If a command, flag or output changed: `docs/` says so
- [ ] The title reads `type(scope): summary` (`feat`, `fix`, `docs`, `ci`, …): it becomes the commit message
