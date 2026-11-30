# Security policy

bark-gate guards push access to people's phones, so security reports are
welcome.

## Reporting a vulnerability

Report privately through GitHub: open the repository's **Security** tab and
choose **Report a vulnerability**. Please do not open a public issue or pull
request for a vulnerability.

Include what you found, how to reproduce it, and the version (`bark-gate
-version`). Use only synthetic values: never send real tokens, device keys,
prefixes or hostnames.

## Supported versions

Fixes go into the latest release. Upgrade to it before reporting, if you can.

## Scope

The [security model](README.md#security-model) lists what bark-gate protects
against and what it does not. Issues in bark-server or the Bark app themselves
belong to their own projects, unless bark-gate makes them worse.
