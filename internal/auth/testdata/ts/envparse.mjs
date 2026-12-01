// Parses each string of a JSON array read from stdin as an --api-key-file
// with a meshy-cli 0.x package's own parser, and prints the outcomes:
// node envparse.mjs <meshy-cli package dir>
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [pkg] = process.argv.slice(2);
const { parseEnvFile } = await import(pathToFileURL(join(pkg, "dist", "internal", "env-file.js")).href);
let input = "";
for await (const chunk of process.stdin) input += chunk;
const outcomes = JSON.parse(input).map((text) => {
  try {
    return { key: parseEnvFile(text, "keys.env").apiKey ?? "" };
  } catch (err) {
    return { code: err.code };
  }
});
process.stdout.write(JSON.stringify(outcomes));
