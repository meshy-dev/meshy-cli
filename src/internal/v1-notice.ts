/**
 * API v1 deprecation notice (D-098): two `notice:` lines on stderr at the end of
 * every command outside LOCAL_COMMANDS. On 2027-03-15 the Meshy API v1
 * endpoints that have a v2 version stop working, and most 0.8 commands use
 * them, so the people, scripts, CI jobs
 * and agents running them need to hear it before their commands start
 * failing.
 *
 * Unlike the update notifier it shows whoever is watching: it ignores
 * --no-update-check and the CI variables, because the Meshy 3D Agent skills
 * pass that flag and CI is where a dead endpoint breaks first. It reads no
 * state, so a run that merges stderr into stdout gets the same lines every
 * time, not once a day. stdout and the envelope are never touched.
 * MESHY_CLI_NO_V1_NOTICE turns it off.
 */

import { painterFor, plain } from "./color.js";
import { PACKAGE_NAME } from "./version.js";

/** Any non-empty value turns the notice off. */
export const V1_NOTICE_OPT_OUT = "MESHY_CLI_NO_V1_NOTICE";

/** The two lines, without the `notice:` prefix; the upgrade command names the installed package. */
export function v1NoticeLines(packageName: string = PACKAGE_NAME): [string, string] {
  return [
    "Meshy API v1 is deprecated: on 2027-03-15, the v1 endpoints that have a v2 version stop working, and most meshy-cli 0.8 commands use them.",
    `Upgrade to meshy-cli 1.0 (npm i -g ${packageName}@latest; commands and flags change in 1.0). ` +
      "If your agent runs meshy-cli through the Meshy 3D Agent skills, update the skills instead.",
  ];
}

/**
 * Whether this run ends with the notice. `command` is the top-level command
 * Commander dispatched to (undefined when it reached none: a bare `meshy`, or
 * a command line the root rejected). LOCAL_COMMANDS and help get no notice.
 */
export function shouldShowV1Notice(
  command: string | undefined,
  localCommands: ReadonlySet<string>,
  env: NodeJS.ProcessEnv = process.env,
): boolean {
  if (env[V1_NOTICE_OPT_OUT]) return false;
  return command !== undefined && command !== "help" && !localCommands.has(command);
}

type NoticeStream = {
  isTTY?: boolean;
  write(s: string, cb: (err?: Error | null) => void): unknown;
  on?(event: "error", listener: (err: Error) => void): unknown;
};

/**
 * Write the notice to stderr and resolve once the write completes, so the
 * process.exit() that follows does not cut it off. A stderr nobody reads any
 * more (EPIPE) must not turn the command's exit code into 1, so its error is
 * ignored; the listener stays, as the process exits right after.
 */
export function printV1Notice(stream: NoticeStream = process.stderr): Promise<void> {
  // Plain text whenever stderr is not a terminal, FORCE_COLOR included: scripts
  // and logs that read these lines get no escape codes.
  const paint = stream.isTTY ? painterFor(stream) : plain;
  const text = v1NoticeLines()
    .map((line) => `${paint("notice:", "yellow")} ${line}\n`)
    .join("");
  stream.on?.("error", () => {});
  return new Promise((resolve) => {
    stream.write(text, () => resolve());
  });
}
