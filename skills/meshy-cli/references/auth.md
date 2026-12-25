# Sign in, or reuse a login

Cloud commands need a credential; local work (inspecting, preparing or measuring a file, finding
or starting a slicer), `schema` and `operations` do not. Settle the runner first
([setup.md](setup.md)).

Contents: 1 reuse a session · 2 first login · 3 one identity per job · 4 API keys · 5 the China
site · 6 DeepSeek Harness · 7 signing out.

## 1. Reuse a working session before logging in

```bash
meshy auth status --format json
```

Every command, auth included, prints one `meshy.cli/v2` envelope on stdout
([output.md](output.md)). `auth status` only reads the stored credential, without a network
call, so it says whether a credential exists, not whether the site still accepts it:

- exit 0, `result.authenticated: true`: a credential exists. `result.source` says where it came
  from (`env`, `env-file`, `host` or `file`), `result.kind` whether it is an `api_key` or an
  `oauth` login, and `result.account` who is signed in when the site reported it (may be
  absent). Confirm it with the free balance call below.
- exit 3, `ok: false`, `error.code: "auth"`, `result.authenticated: false`: no usable credential.
  With `result.needs_login` the site stopped accepting that stored login: sign the same profile
  in again, as the first bullet below says. Without it, an empty `result.profiles` (`[]`) means
  nothing is stored: log in (section 2). A stored login this shell cannot read: see below.

```bash
meshy balance get --format json
```

Exit 0 means the session works: continue with this account. **No new login.** Two exit 3s are no
expired login, from any command: follow [troubleshooting.md](troubleshooting.md), *Sign-in and
connectivity*, for an `error.message` that starts `The stored login cannot be read` (start no login)
and for an `error.http_status` of 403. Any other exit 3 means the site refused the credential; `auth status` says which kind:

- Not a refusal: a stored login due for a refresh, in a shell that cannot write the credentials
  file (a sandbox), also exits 3, with an `error.message` saying the refresh needs to write the
  credentials file and no `error.recovery`; `auth status` still shows the login. It is fine as
  it is: run the same command again outside the sandbox, asking the user to allow that if the
  host requires approval, and start no login.
- `kind: "oauth"` from `source: "file"`, or `needs_login`: the stored login expired or was revoked.
  When `balance get` or `auth status` names a login in `error.recovery.command` whose `--region` is
  the job's site, run that command, adding `--format json`: the CLI writes one only for the profile
  and the region the login was stored for, and a `MESHY_REGION` or `--region` the job sets can point
  elsewhere. Otherwise do not sign in from here: a login the CLI did not write can land in another
  profile or site (a plain `auth login` writes `default`, for the active profile's site). Stop
  before any paid step and ask the user to sign that profile in again in their own terminal, on the
  job's own API base and credentials settings, as `error.hint` says. On a production site that is
  `meshy auth login --profile PROFILE --region global` (or `--region cn`); on any other API base it
  is `meshy auth login --profile PROFILE --base-url-v2 BASE` with the job's base, and the job's
  `MESHY_CONFIG_DIR` or `MESHY_CREDENTIALS_PATH` unchanged, so the login lands in the store the job
  reads. PROFILE is the job's own `--profile`, or without one `result.needs_login.profile` of the
  refused `auth status` (a refused status carries no `result.profile` or `result.base_url`); the
  site is the one the job has used so far (section 3). When you cannot tell which profile or site
  that is, say so and let the user name it, still before any paid step. When they say it is done,
  run `auth status` and the free `balance get` with the job's own flags; a bound job checks the
  account and site as section 3, *After a new sign-in*, says before any paid step.
- `kind: "api_key"`, from any source (`env`, `env-file` or a key stored in a profile): the key
  itself was refused. Tell the user; a login would not replace an environment key (section 4),
  and would make another profile active, possibly for another account.
- `source: "host"`: the host app supplied the credential; ask the user to sign in again there.

Any other failure, such as exit 7 `network`, is not an auth problem: do not start a login or
delete credentials; see [troubleshooting.md](troubleshooting.md).

## 2. First login: one browser approval, then resume the original request

```bash
meshy auth login --format json
```

In mainland China, or when the user asks for the China site, add `--region cn` (section 5): the
code is then entered at `meshy.cn`.

The CLI signs in with a device code. It writes the instruction to **stderr**, then polls until
the user approves or the code expires (about 10 minutes):

```text
To sign in, open https://www.meshy.ai/oauth/device and enter the code WXYZ-1234
  (or open https://www.meshy.ai/oauth/device?user_code=WXYZ-1234)
Waiting for the approval (the code expires in 10m0s)...
```

Read that instruction as soon as it appears (ignore preceding npm notices) and show the URL
and user code **verbatim** in a **commentary/progress message, never a final answer**,
as a clickable link plus the code to type. Do not wait for the command to exit first, and do
not summarise the code. Then say what happens next, assuming they have never seen the page:
open the URL, sign in to Meshy if asked, type the code, approve. Nothing is copied back into
the chat — the CLI receives the credential itself.

### Keep the agent turn alive

Run the login as a running tool session and keep waiting on that **same** session in this turn,
with the host's own tool for reading a running command, until it exits. Browser approval ends
the CLI process, not your turn, and a process still running when the turn ends has nobody to
read its result. So do not detach it (`&`, `nohup`, a new terminal), do not end the turn with
"authorize and I will continue", and do not ask the user to reply "done". A tool yield or timeout
is not a code expiry. While it polls, do not start a second login, kill it or poll the API
yourself; send a brief progress note during a long wait. A host whose own instructions say it
wakes the session when a background command exits follows that procedure instead.

On approval the CLI prints the envelope with `result.status: "logged_in"` to stdout and exits 0.
Then:

1. Run `meshy balance get --format json`; its exit 0 is the proof that the login works. Then
   `meshy auth status --format json`: for a job not bound to an identity yet it sets the
   account and site; a bound job goes on only as section 3, *After a new sign-in*, says.
2. **Continue the request the user originally made**, with the same inputs, output path and
   budget they already gave. Logging in is not the deliverable.

Failure branches — each is a different recovery, so read the error rather than retrying blindly:

- **Browser never opened / user is on another device**: the URL and code in the stderr lines are
  all they need; they can open it anywhere they are signed in to Meshy.
- **Code expired or was denied** (`error.details.oauth_error` names it: `expired_token` is exit
  8, `timed_out`; `access_denied` is exit 3, `auth`): run the *same* login command again, with
  its profile, site and other flags, for a fresh code. Never re-run a paid create for a login.
- **Network blocked by a sandbox** (exit 7 within a second, `error.code: "network"`, a message
  about reading the OAuth metadata, before any URL or code appears): the shell cannot reach
  Meshy, so no login can finish there. Run the *same* command again with network access or
  outside the sandbox, asking the user to allow it if the host requires approval. Do not follow
  the error's `--with-key` hint, probe the network with `curl`, or look for a credential to
  reuse (section 3).
- **Credentials directory not writable** (exit 11, `error.code: "local_io"`, "cannot write the
  credentials file", before any code appears): the login could not be stored here, so the CLI
  does not ask the user to approve it. Run the same command outside the sandbox.
- **The site offers no device sign-in** (exit 3, `error.code: "auth"`, `error.recovery.action:
  "use_api_key"`): ask the user to hand the CLI their own key as section 4 says, never typed
  into a command. Never ask for the key in chat.
- **The host cannot wait in the turn** (no tool reads a running command, or progress messages
  reach the user only when the turn ends): ask the user to run the login in their own terminal,
  as the same OS user, and to reply when it says they are signed in. Give them the command you
  would have run, not a bare `meshy auth login`: with the job's `--region cn`, `--profile` or
  `--base-url-v2`, through the same runner, and with the job's `MESHY_CONFIG_DIR` or
  `MESHY_CREDENTIALS_PATH` set when it has one (section 3), or the login lands on another site or
  in a store this job does not read. Then run `auth status` and `balance get` with the job's own
  flags: continue only when both succeed and `result.base_url` of the status is the job's site,
  and, for a bound job, as section 3, *After a new sign-in*, says. There is no split two-step
  login in 1.x.

Never show a token or a signed URL to the user or copy one into chat or a file: task results and
sidecars carry signed URLs, so report paths and task ids instead of pasting them. Do not pass
`auth status --show-token`.

## 3. One identity per job

A job runs as one account on one site, fixed by how its first command ran: the credential
(`--profile NAME`, `--api-key-file FILE` or a `MESHY_API_KEY` in the environment), any
`MESHY_CONFIG_DIR` or `MESHY_CREDENTIALS_PATH`, and the API base the CLI resolved for it:
`result.base_url` of the job's first successful `auth status`, whichever of `--base-url-v2`,
`MESHY_BASE_URL_V2`, `MESHY_REGION`, the host or the profile chose it. Every later signed-in
command of that job runs on the same ones: status and balance checks, creates, waits, task
lists, downloads, a reconciliation, a recovery, and a login you ask the user to run. Where the
environment may differ from the first command's (another shell, the user's terminal, a variable
no longer set), pass that base as `--base-url-v2`. A command that drops one can read another
account's tasks, or send the credential to another site; when the job's site is not known,
confirm it before any signed-in command.

When that first `auth status` read a login stored in a profile (`source: "file"`), its
`result.profile` is part of the identity: pass it as `--profile` on every later signed-in
command, where the host allows the flag (section 6). Without it each command takes whichever
profile is active then, and any `auth login` (the user's, another session's) changes that for
every session. When that profile is gone or holds another login, it is a new sign-in: *After a
new sign-in* below.

The default store is `~/.config/meshy/credentials.v2.json` (mode 0600); the key or tokens in it
are encrypted under a key the OS keeps (Keychain, DPAPI or the Secret Service; a `master.key`
file where none is usable). Every skill and tool that runs the CLI as the same OS user with the
same configuration reuses it, and 0.8 releases of the CLI read the same file. Changing the
working directory does not require another login. Different users, machines, containers or
configuration directories do not automatically share sessions.

`MESHY_CONFIG_DIR` changes the configuration directory; `MESHY_CREDENTIALS_PATH` overrides the
credentials file. Keep these settings consistent. Only the CLI touches the configuration
directory: never read, copy, move, edit or delete a file there, never look for credentials
anywhere else, and do not copy tokens between tools.
`auth status` lists the stored `profiles` and the `active_profile`. `--profile NAME` picks a
stored login for one command; `auth login --profile NAME` stores a login under that name and
makes it the shared active profile, so do not log in to another profile independently in
concurrent workflows.

**After a new sign-in.** What a sign-in or a new credential means depends on whether the job
is bound to an identity yet:

- **Not bound**: no `auth status` of the job has succeeded so far (the first one found no
  credential, or a refused one). The sign-in gives the job its identity: the first `auth status`
  that succeeds after it sets the account and site. Continue the request.
- **Bound**: an `auth status` of the job has succeeded. A later sign-in or credential can be
  another account: the browser approves whichever account is signed in to Meshy there, the
  profile name and site stay the same, a key the user hands over (as Creative Lab asks,
  `use_api_key`) can be any account's, and a balance call succeeds on any account. So before the
  next paid step, whether or not the job has spent yet, run `meshy auth status --format json`
  with the job's own flags. Its paid steps go on only when `result.account` and
  `result.base_url` are the ones of the job's first successful `auth status`. `account` comes
  only with a credential stored in a profile (`source: "file"`), and not always: without it, then
  or now (always so for a key from the environment or a key file, or the host's), the check
  cannot pass. When
  it does not pass, the job's paid steps stay stopped, and the user's word does not lift that:
  tell them which account and site the job ran on. Its free reads go on (following, reading and
  downloading its tasks): on another account they find no task and spend nothing.

Work on the new credential is a new job: start it only when the user asks for it, told that the
credential may be another account and that the first job's tasks stay with the first one. It is
bound by its own first `auth status`. To run it on an API key, follow section 4: the key comes
from the user's secret settings into `MESHY_API_KEY`, the job's `--profile` is dropped (it is
refused while a key from the environment supplies the credential), and the site stays the one
the user asked for, passed as `--base-url-v2`.

The CLI refreshes stored OAuth tokens as commands need it. Where it cannot write the store (a
sandboxed shell) it leaves the login alone instead: a still-valid token keeps working, and one
due for a refresh fails with exit 3 (`auth`) whose message says the refresh needs to write the
credentials file — run the command outside the sandbox rather than signing in again inside it.

## 4. API keys

Credential priority is `MESHY_API_KEY` > explicit `--api-key-file` > the DeepSeek Harness
plugin's session > stored profile (`--profile`, else the active one). An existing environment
key overrides browser login; report `source` when diagnosing account selection, and do not
change the user's environment or account implicitly. `--profile` is refused while an
environment key, a key file or the plugin's session supplies the credential.

There is no automatic `.env` discovery. If the user chooses a project key file, pass its
explicit path on authenticated commands. `auth status --api-key-file ./.env` reports it as
`source: "env-file"` but does not check the key, so verify that branch with a free balance call:

```bash
meshy balance get --api-key-file ./.env --format json
```

The CLI reads only `MESHY_API_KEY` from that file and never executes it. Do not source or
display it. Never ask for an API key when browser login is available (Creative Lab, which takes
only an API key, is the exception), and never copy keys or tokens into the conversation, shell
profiles or a new file. Share masked status and actionable errors only.

Keys are made at <https://www.meshy.ai/developers/keys>. The user hands one to the CLI without
typing it into a command line, which a shell keeps in its history: `MESHY_API_KEY` set through
the host app's, the CI system's or the operating system's secret settings, or a key file only
they can read that holds `MESHY_API_KEY=` and the key (written with an editor), passed with
`--api-key-file`. For that reason do not suggest `auth login --with-key`, which takes the key as
an argument.

## 5. The China site

One Meshy account works on both sites with the same credits; only the hosts differ. When the
user is in mainland China or asks for the China site, sign in with `--region cn` instead of the
plain login in section 2, with the same procedure (the code is entered at `meshy.cn`):

```bash
meshy auth login --region cn --format json
```

The CLI remembers the region on the profile, so later commands call `api.meshy.cn` on their own;
`--region global` on a new login switches back. For an API-key session set `MESHY_REGION=cn`
instead; in DeepSeek Harness the site is the one the plugin signed in to (section 6).
`auth status` shows the resolved API origin in `result.base_url`. Do not move a user to the China
site unasked.

## 6. DeepSeek Harness

With the Meshy plugin ([setup.md](setup.md), section 2), every command goes through the plugin's
`meshy` tool, and the shell there cannot store a login: never run `auth login`, set
`MESHY_CONFIG_DIR` or copy a credential file in it. An exported `MESHY_API_KEY` never reaches the
CLI (the harness removes credential-shaped variables), and the tool refuses `--api-key-file`:
the plugin's sign-in is the credential there. That tool's CLI reads the sign-in the plugin
stored, not the plugin's session, so through the tool `--profile NAME` still picks another
profile the user stored.

Local work needs no sign-in: do it even when `auth status` reports none. For cloud work a missing or
refused sign-in goes to the plugin, whatever `source` `auth status` reports (the tool's CLI reads
the sign-in the plugin stored, so it can say `file`): the sign-in branches of sections 1 and 2 and
of [troubleshooting.md](troubleshooting.md), and an `error.recovery.command` that signs in, do not
apply there. The exception is a refused API key (`kind: "api_key"`): tell the user, as section 1
says, and start no sign-in, which would replace the stored key. So is a stored login this shell
cannot read (section 1): follow its reason ([troubleshooting.md](troubleshooting.md)); where that
allows a sign-in, the user signs that profile in again, not `meshy_sign_in` (it signs in `default`
only). Otherwise call the `meshy_sign_in` tool (`region: "cn"` for the China site), show the user
its link and code, and retry once they say they approved; or ask them to sign in from Settings →
Meshy. Then run `auth status` and `balance get` again:

- The job is not bound to an identity yet (section 3): go on once both succeed.
- The job is bound: sign in on the job's own site.
  Its free reads go on (following, reading and downloading its tasks): on another account they
  find no task and spend nothing. Its paid steps go on only when `auth status` reports the
  job's account (`result.account`) and site (`result.base_url`) again, and its profile
  (`result.profile`) was `default`, the profile the plugin signs in, both in the job's first
  `auth status` and now (section 3). When the account is not reported, a profile is not
  `default`, or anything differs, its paid steps stay stopped, and the user's word does not lift
  that: tell them which account and site the job ran on. A job started after the sign-in runs on
  it.

## 7. Signing out

Only when the user asks. `meshy auth logout --format json` removes the active profile's login
(`--profile NAME` another one; `--all` the whole credentials file) and revokes an OAuth login on
the server first; `result.revoked` lists the logins it revoked. When the revocation fails, the
login is still removed here with a `revoke_failed` warning and may stay valid on the server until
it expires: tell the user. An API
key stays valid after a logout; the user revokes it in their Meshy account.
