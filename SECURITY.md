# Security policy

Workspace runs commands on behalf of a model, so its confinement is the product. A report
that the confinement can be escaped, that a secret reaches a command, a result or a log, or
that the daemon accepts a call without its token, is the kind of report this project most
wants.

## Reporting a vulnerability

Please report it privately, through GitHub's private vulnerability reporting: on this
repository, open **Security**, then **Report a vulnerability**. Do not open a public issue
or a pull request for it.

Include what you did, what you expected and what happened, the version (`workspace
--version`), the platform (macOS with Seatbelt, or Linux with bubblewrap, or the Docker
deployment), and the configuration if it matters. A failing test is the best report.

You can expect an acknowledgement and then a fix, or an explanation of why it is not a
vulnerability, as soon as the maintainer can; this is a one-person project and no response
time is promised. Once a fix is released, the report can be made public, and you will be
credited if you wish.

## What is and is not a vulnerability

The security model, with its stated limits, is in the [README](README.md#security-model).
In short, these are **in scope**: a command writing outside the workspace, reading a path
the configuration hides or denies, reaching a host that is not allowed, reading the
daemon's token, its state or a secret it was not exposed to; a call served without a valid
token; a secret in a log, a refusal or a result; a commit or push that carries a path
the configuration denies.

These are **known limits, not vulnerabilities**: that on macOS under Seatbelt a command can
read another process's environment; that a tracked symlink's target string shows in a diff;
that a host on the allow list is open to every command of the workspace; that a command
shares the host's kernel.

## Supported versions

Only the latest release is supported.
