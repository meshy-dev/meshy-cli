# Security policy

## Reporting a vulnerability

Report vulnerabilities privately, through GitHub: on this repository's
[Security tab](https://github.com/meshy-dev/meshy-cli/security), choose
**Report a vulnerability**
([direct link](https://github.com/meshy-dev/meshy-cli/security/advisories/new)).
Do not open a public issue for it.

Say which version (`meshy --version`) and platform are affected, and how to
reproduce the problem. Do not include a real API key or token.

If one was exposed:

- An API key: revoke it at <https://www.meshy.ai/developers/keys>.
- A login: with meshy-cli 1.x, `meshy auth logout --profile <name>` asks the
  server that issued the login to revoke it, then removes it from the
  machine; the result's `revoked` list names the profile once the server has
  revoked it. If it does not (a `revoke_failed` warning, or no such profile
  on that machine), or the login is no longer on any machine you can reach,
  revoke it in your Meshy account on the site it came from, under
  Settings → Authorized apps. meshy-cli 0.8 only removes a login from the
  machine.

## Supported versions

Security fixes ship in a new release of meshy-cli 1.x; upgrade with
`npm install -g meshy-cli@latest`.
