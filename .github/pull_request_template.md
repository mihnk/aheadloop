**What and why**

**How it was tested**
- [ ] `make vet` and `go test -race -short ./...`
- [ ] `go test -count=1 -timeout 30m ./test/e2e/` (Docker), if execution, caching or gates changed
- [ ] `cd frontend && pnpm check`, if the console changed
- [ ] Fail-closed tests for new gate, evidence, reuse or authorization logic

**Compatibility**
Changes to verification identity, stored state, protocols or the
configuration format, and how they are migrated.
