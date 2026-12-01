// Writes the profiles of profiles.json for one credentials file with the
// credential store of a meshy-cli 0.x package, as that release's own login
// would: node write.mjs <meshy-cli package dir> <credentials file>
// The key store is the one that release picks (MESHY_KEYRING=file forces the
// key file).
import { readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { pathToFileURL } from "node:url";

const [pkg, file] = process.argv.slice(2);
const { saveProfile, updateCredentials } = await import(pathToFileURL(join(pkg, "dist", "internal", "credentials.js")).href);
const spec = JSON.parse(readFileSync(new URL("profiles.json", import.meta.url), "utf8"))[basename(file)];
for (const [name, profile] of Object.entries(spec.profiles)) {
  saveProfile(file, name, profile, { makeActive: false });
}
updateCredentials(file, (state) => {
  state.active_profile = spec.active_profile;
});
