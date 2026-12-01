// Prints a credentials file as a meshy-cli 0.x package reads it, with every
// profile's secrets opened: node read.mjs <meshy-cli package dir> <credentials file>
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [pkg, file] = process.argv.slice(2);
const { profileSecrets, readCredentials } = await import(pathToFileURL(join(pkg, "dist", "internal", "credentials.js")).href);
const state = readCredentials(file);
const profiles = {};
for (const [name, profile] of Object.entries(state.profiles)) {
  const { secret, hint, ...rest } = profile;
  profiles[name] = { ...rest, ...profileSecrets(file, profile) };
}
process.stdout.write(JSON.stringify({ active_profile: state.active_profile, profiles }));
