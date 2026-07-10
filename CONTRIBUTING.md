# Contributing

ReleasePlane accepts focused issues and pull requests. Before contributing:

1. Do not include private repository names, deployment endpoints, credentials, customer data, or captured production logs.
2. Add tests for state-machine, adapter, manifest, and security-sensitive changes.
3. Preserve the trust boundary: agent output is untrusted input and cannot directly authorize merge or deployment.
4. Run `make check` before opening a pull request.

New built-in integrations should preserve the existing adapter boundary instead of adding provider-specific behavior to the workflow engine. A public out-of-process plugin protocol is planned but is not part of v0.1.
