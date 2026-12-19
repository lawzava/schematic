# Contributing

Schematic uses Apache-2.0. Review section 5 of [the license](LICENSE)
before submitting a contribution. Do not include code or assets you
don't have the right to contribute.

Start with the [README](README.md) and follow the
[installation guide](docs/install.md) to run Schematic locally.
The [block catalog](docs/block-catalog-and-model.md) describes how
blocks connect and what the acceptance tests cover.

Keep each change small and focused on one issue. For a behavior change,
write a test that fails first, then make it pass. Update the docs if
the change affects how people use Schematic.

Run the checks in the [CI workflow](.github/workflows/ci.yml) from a Git
checkout. The release tests read the commit and its timestamp from Git.
In your pull request, explain what changed, link the issue and include
the relevant test output.

Treat everything you share as public. Check the diff, logs and screenshots
for personal names, email addresses, IP addresses, hostnames, device
models, tokens and keys. Remove them before sharing.

For security issues, follow [SECURITY.md](SECURITY.md).
