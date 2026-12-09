# Security policy

## Reporting a vulnerability

Report vulnerabilities privately, through GitHub: on this repository's
[Security tab](https://github.com/meshy-dev/meshy-cli/security), choose
**Report a vulnerability**
([direct link](https://github.com/meshy-dev/meshy-cli/security/advisories/new)).
Do not open a public issue for it.

Say which version (`meshy --version`) and platform are affected, and how to
reproduce the problem. Do not include a real API key or token. If one was
exposed: revoke an API key at <https://www.meshy.ai/developers/keys>, and
sign a login out with `meshy auth logout`, which asks the server to revoke it.

## Supported versions

Security fixes ship in a new release of meshy-cli 1.x; upgrade with
`npm install -g meshy-cli@latest`. meshy-cli 0.8, on the `release/0.8`
branch, gets no further fixes.
