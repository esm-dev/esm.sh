import { chmodSync, linkSync, renameSync, rmSync } from "node:fs";
import { cached, download, nativeBinary } from "./bin/binary.mjs";

const temp = cached + "." + process.pid + ".link";

try {
  const native = nativeBinary();
  if (process.platform !== "win32") {
    linkSync(native, temp);
    chmodSync(temp, 0o755);
    renameSync(temp, cached);
  }
} catch {
  await download();
} finally {
  rmSync(temp, { force: true });
}
