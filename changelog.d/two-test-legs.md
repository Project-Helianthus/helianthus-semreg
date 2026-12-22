CI runs the tests in two legs, `./semreg/v1/...` and every other package, and
the `validate` job passes only when both pass. `./scripts/ci_local.sh` accepts a
package list and tests every package without one. The longest catalog,
publication and command path tests run in parallel. Two host tests no longer
fail on a loaded computer. No public behaviour changes.
