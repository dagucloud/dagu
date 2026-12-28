# Contributing to Dagu

Thank you for considering to help improve Dagu! We welcome contributions from anyone on the internet.

You do not need to understand the whole repository before making a useful first change.

## First 15 Minutes

1. Fork the repository and clone it locally.
2. Pick a small issue, then comment on it to claim the work. Ask in [Discussions](https://github.com/dagucloud/dagu/discussions) if you have questions or get stuck for 20 minutes; that is expected.
3. Choose the track closest to your change:

| Track | Start with | First check |
| --- | --- | --- |
| Docs / examples | A Markdown file or `examples/` | No build is required; validate a changed DAG with `dagu validate` if you have the binary available |
| UI | `ui/` | Start the backend with `make run-server`, then run `cd ui && pnpm install && pnpm dev` |
| One executor | `internal/runtime/builtin/EXECUTOR_PACKAGE` | `make test TEST_TARGET=./internal/runtime/builtin/EXECUTOR_PACKAGE` (replace `EXECUTOR_PACKAGE` with the package name) |
| API / CLI | `internal/service/frontend/api/v1` or `internal/cmd` | `make test TEST_TARGET=./internal/service/frontend/api/v1` or the matching package |

For a first PR, change only the files needed for the issue. You do not need to learn every package or run the full test suite before opening a focused PR.

## How to Contribute

We welcome contributions of all kinds, including:

- Help other users by answering questions and providing support
- Suggest new features or improvements
- Improve documentation and examples, or provide use cases
- Refactor code for better readability and maintainability
- Fix bugs or add missing tests
- Add new features based on issue discussions
- Review and provide feedback on PRs

Examples in `examples/` show how to use a Dagu feature. A pull request that
adds an example to promote a product, website, or service, or that only
repeats what an existing example already shows, will be closed.

## Development

Prerequisites depend on your track:

- [Go (latest stable)](https://go.dev/doc/install) for Go and backend changes.
- [Node.js (latest stable)](https://nodejs.org/en/download/) and [pnpm](https://pnpm.io/installation) for UI changes.
- Go is also needed for the UI development loop, since starting the backend builds it.
- Docs-only changes do not require the Go toolchain.

### Nix

If you use [Nix](https://nixos.org/download/), the flake gives you Go, Node.js, pnpm, make and the host tools the Makefile calls:

```bash
nix develop
```

The Makefile installs its Go tools and `protoc` into `.local` itself. Docker and Zig, used only by the image and keepalive targets, are not included.

Building frontend assets:

```bash
make ui
```

Building binary:

```bash
make bin
```

## Running Tests

Run the smallest relevant check first. For a first code change, pass the Go
package you touched through `TEST_TARGET`:

```bash
make test TEST_TARGET=./path/to/changed/package
```

For UI changes:

```bash
cd ui
pnpm install
pnpm test
```

Docs-only and example-only changes do not need Go tests. If an example changes a DAG, validate it with the `dagu` binary when available.

The full repository check is primarily for CI and maintainers. Run it locally
when practical:

```bash
make lint
make test
```

To run tests with code coverage analysis:

```bash
make test-coverage
```

After changing Go files, run `make fmt` and check the diff before opening the PR.



## Frontend

Starting the backend server on port 8080:

```bash
make run-server
```

Starting the development server:

```bash
cd ui
pnpm install
pnpm dev
```

Navigate to [http://localhost:8081](http://localhost:8081) to view hot-reloading frontend.

### Code Standards

- Write unit tests for any new functionality
- Aim for good test coverage on new code
- Test error conditions and edge cases

### Pull Requests

Before submitting:

- [ ] The smallest relevant test or validation command passes
- [ ] `make lint` passes for Go changes when practical
- [ ] New code includes tests when behavior changes
- [ ] Documentation updated if applicable
- [ ] Commit messages following the [Go Commit Message Guidelines](https://go.dev/wiki/CommitMessage)

### Credit

When a maintainer builds on your pull request, patch, or idea, the commit
names you in a `Co-authored-by` line, and the release notes credit you.
People who shipped a feature or helped over time are listed on the
[Credits](https://docs.dagu.sh/overview/credits) page.

### Review Process

- All PRs are reviewed by [maintainers](https://github.com/dagucloud/dagu/graphs/contributors).
- Community members are encouraged to review and provide feedback.
- CI runs lint and the Linux unit and integration tests on every push. The
  Windows, conformance, and E2E checks run once a maintainer adds the
  `full-ci` label, usually after review. The Windows tests also run when a PR
  changes Go code built only for Windows, or with the `windows-ci` label.
  Draft PRs run no checks.

## Issues

### Bug Reports

When reporting bugs, please include:

- Operating system and version
- Steps to reproduce the issue (example DAG yaml is very helpful)
- Expected behavior
- Actual behavior
- Relevant logs or error messages

### Feature Requests

When requesting features, please describe:

- Clearly describe the feature and its use case
- Explain why it would be valuable
- Consider backward compatibility
- Provide examples if possible

## License

By contributing to Dagu, you agree that your contributions will be licensed under the **Apache License 2.0**, or under the **MIT License** for the files that [LICENSING.md](./LICENSING.md) lists as MIT-licensed. Dagu moves from the GNU General Public License v3.0 or later to Apache-2.0 in v3.0.
