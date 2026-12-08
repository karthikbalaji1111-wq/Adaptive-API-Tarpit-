# Security

## Reporting a problem

Please report anything you think is a security problem privately,
through the Report a vulnerability button on the repository's Security
tab on GitHub. Do not open a public issue or pull request for it.

Include what you found, how to reproduce it, and which version or commit
you tested. You should hear back within a week. Once a fix is released,
the changelog credits the reporter unless they would rather it did not.

## Supported versions

Fixes go into the latest release. Older releases do not get updates, so
upgrade to the latest to receive a fix.

## Scope

The proxy is built to face hostile clients, so anything a client can
send that crashes it, slows it for other clients, makes it hand real
data to a client the policy says should get fake data, or reveals the
deception secret counts. So does anything that lets a dashboard user or
API key act beyond its role or tenant, and any way to make the control
plane send alerts to addresses it should refuse.

docs/security.md describes the threat model and the defences in place.
