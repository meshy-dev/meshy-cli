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
- A login: `meshy auth logout --profile <name>` asks the server that issued it
  to revoke it, then removes it from the machine. If it reports a
  `revoke_failed` warning, or the login is no longer on any machine you can
  reach, revoke it in your Meshy account on the site it came from.

## Supported versions

Security fixes ship in a new release of meshy-cli 1.x; upgrade with
`npm install -g meshy-cli@latest`.
