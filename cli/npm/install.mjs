import { chmodSync, linkSync, renameSync, rmSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { cached, download, nativeBinary } from "./bin/binary.mjs";

const windows = process.platform === "win32";
const launcher = fileURLToPath(new URL("./bin/esm.mjs", import.meta.url));
const temp = launcher + "." + process.pid + ".link";

try {
  const native = nativeBinary();
  if (!windows) {
    linkSync(native, temp);
    chmodSync(temp, 0o755);
    renameSync(temp, launcher);
  }
} catch {
  await download(windows ? cached : launcher);
} finally {
  rmSync(temp, { force: true });
}
