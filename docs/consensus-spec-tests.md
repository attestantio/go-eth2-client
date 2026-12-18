# Consensus-spec vector checks

The read-only `consensus-spec-vectors` workflow checks Gloas mainnet static
vectors from the highest semantic version among published
[consensus-specs releases and prereleases](https://github.com/ethereum/consensus-specs/releases).
It ignores drafts and does not fall back to an older version if the selected
release does not have usable vectors. It runs when a PR opens, reopens, or gets
new commits, and on manual dispatch.
It does not run on pushes to `master`, on a schedule, or write issues. GitHub
can dispatch it manually once the workflow is on the default branch. New PR
runs cancel superseded ones; manual runs are independent.

The check is not required for merge. Existing codec failures or coverage gaps
can leave it red even when a PR adds no regression. A new upstream release does
not refresh an untouched PR; rerun the check if its logged release is stale.

PR runs test GitHub's merge preview, not the PR head alone. Manual runs test
the selected ref. The vector log identifies the tested commit, the release tag
once resolved, and the SHA-256 of `mainnet.tar.gz` after verification.

## Coverage

- `ssz_random` checks YAML and SSZ round-trips and hash-tree roots. YAML numbers
  are normalized for comparison; this is not strict YAML scalar conformance.
- `ssz_limit` checks the SSZ codecs for types registered in the Go harness.
  Valid values must decode, match the root, and re-encode to the same bytes.
  Invalid values must be rejected by the decoder. Types not reached by the
  harness remain in the required inventory and are reported as unexecuted.

A pass requires every nonexcluded archive case to execute exactly once and
pass. The runner reconciles native `go test -json` terminal events with the
archive inventory. A failed covered case reports `fail`, even if some cases
were not executed. Runner-level setup failures or incomplete evidence without
a covered failure report `not-run`. Neither result is a pass. A job that stops
before the vector step has no vector verdict or log artifact; see its step logs.

The Gloas type exclusions are explicit in
[the runner](../.github/scripts/consensus_vectors.py). They do not imply an
excluded production type is absent. New types and suites cannot silently
increase the claimed coverage. Older-fork harness repairs do not declare any
older-fork support. This check does not cover the minimal preset, state
transitions, gossip, or live HTTP compatibility.

## Local verification

Requires Go, Python 3.12+, curl, and GitHub CLI authenticated for public API
access. The `latest` lookup requires `gh api --slurp` support; check
`gh api --help`. The runner checks the released archive digest and extracts
only the selected fork's mainnet static fixtures. Allow about 1 GB for the
download.

```sh
(
  set -eu
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' EXIT
  GOTOOLCHAIN=auto python3 .github/scripts/consensus_vectors.py latest gloas "$work/vectors"
)
```

Replace `latest` with the exact release tag from the CI log to reproduce a run
against the same release. Use the logged checkout, including the merge preview
for a PR run, to reproduce the same code. CI uploads the vector log when
available; redirect output to a file if you need to keep local evidence.
