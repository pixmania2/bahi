# The Bahi contract (read-only copy)

`openapi.yaml`, `events/` and `examples/` are copied from
[`contracts/bahi/v1`](https://github.com/pixmania2/money-stack-platform/tree/main/contracts/bahi/v1) in the platform
repository, which is the source of truth. **Never edit them here.** `PIN` names the commit or tag of the copy.

To change the contract:

1. Change it in `money-stack-platform` and get that merged.
2. Put the new tag or commit in `PIN`.
3. Run `make contract` and commit the result together with the code that needs it.

`make contract-check` compares the copy with the pinned version. CI runs it on every pull request.

The tests check events against the schemas. When the tests of a package end, `internal/testdb` validates every event in the
shared test database, and the package fails if one does not fit. A test that writes an outbox row by hand must therefore write a valid event.
