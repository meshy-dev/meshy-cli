// Takes the credentials lock of a meshy-cli 0.x package, prints "locked",
// and releases it when stdin closes:
// node hold-lock.mjs <meshy-cli package dir> <credentials file>
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [pkg, file] = process.argv.slice(2);
const { acquireCredentialsLock } = await import(pathToFileURL(join(pkg, "dist", "internal", "credentials.js")).href);
const release = acquireCredentialsLock(file);
process.stdout.write("locked\n");
process.stdin.on("data", () => {});
process.stdin.on("end", () => {
  release();
  process.exit(0);
});
