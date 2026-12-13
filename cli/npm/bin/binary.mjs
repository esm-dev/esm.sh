import { chmodSync, createWriteStream, readFileSync, renameSync, rmSync } from "node:fs";
import { createRequire } from "node:module";
import { Writable } from "node:stream";
import { fileURLToPath } from "node:url";

const { platform, arch } = process;
const extension = platform === "win32" ? ".exe" : "";
const target = `${platform}-${arch}`;
export const cached = fileURLToPath(new URL("./esm.sh" + (extension || ".bin"), import.meta.url));

export function nativeBinary() {
  return createRequire(import.meta.url).resolve(`@esm.sh/cli-${target}/bin/esm.sh${extension}`);
}

export async function download(destination = cached) {
  if (!["darwin", "linux", "win32"].includes(platform) || !["arm64", "x64"].includes(arch)) {
    throw new Error(`Unsupported platform: ${target}`);
  }
  const tag = "v" + JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8")).version;
  const url = `https://github.com/esm-dev/esm.sh/releases/download/${tag}/cli-${target}${extension}.gz`;
  const res = await fetch(url);
  if (!res.ok) {
    await res.body?.cancel();
    throw new Error(`Download ${url}: <${res.statusText}>`);
  }
  // A failed download must leave the launcher and any working binary intact.
  const temp = destination + "." + process.pid;
  try {
    const stream = res.body.pipeThrough(new DecompressionStream("gzip"));
    const file = createWriteStream(temp, { flags: "wx" });
    await stream.pipeTo(Writable.toWeb(file));
    if (!file.bytesWritten) throw new Error("Empty CLI download");
    chmodSync(temp, 0o755);
    renameSync(temp, destination);
  } finally {
    rmSync(temp, { force: true });
  }
  return destination;
}
