// Holds a file open for reading the way Node opens it, prints "open", and
// closes it when stdin closes: node hold-open.mjs <file>
import { closeSync, openSync } from "node:fs";

const fd = openSync(process.argv[2], "r");
process.stdout.write("open\n");
process.stdin.on("data", () => {});
process.stdin.on("end", () => {
  closeSync(fd);
  process.exit(0);
});
