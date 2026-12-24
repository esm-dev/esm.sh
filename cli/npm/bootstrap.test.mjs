import { afterAll, expect, test } from "bun:test";
import { spawn, spawnSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const root = mkdtempSync(join(tmpdir(), "esm.sh-bootstrap-"));
afterAll(() => rmSync(root, { recursive: true, force: true }));

const pkg = JSON.parse(readFileSync(new URL("package.json", import.meta.url), "utf8"));
pkg.version = "0.1.1";

function fixture(name) {
  const dir = join(root, name);
  mkdirSync(dir);
  writeFileSync(join(dir, "package.json"), JSON.stringify(pkg));
  for (const file of pkg.files) {
    cpSync(new URL(file, import.meta.url), join(dir, file), { recursive: true });
  }
  return dir;
}

for (const platform of ["darwin", "linux", "win32"]) {
  for (const arch of ["arm64", "x64"]) {
    test(`bootstrap ${platform}-${arch}`, () => {
      const cwd = fixture(`${platform}-${arch}`);
      const result = spawnSync("node", ["--input-type=module", "-e", `
        import assert from "node:assert/strict";
        import childProcess from "node:child_process";
        import { EventEmitter } from "node:events";
        import { existsSync, readFileSync, rmSync } from "node:fs";
        import { syncBuiltinESMExports } from "node:module";
        import { gzipSync } from "node:zlib";

        Object.defineProperty(process, "platform", { value: "${platform}" });
        Object.defineProperty(process, "arch", { value: "${arch}" });
        const { cached, download, nativeBinary } = await import("./bin/binary.mjs");
        assert.throws(nativeBinary, { code: "MODULE_NOT_FOUND" });
        assert.ok(cached.endsWith("esm.sh${platform === "win32" ? ".exe" : ".bin"}"));
        let body = gzipSync("bad").subarray(0, 7);
        let calls = 0;
        globalThis.fetch = async (url) => {
          calls++;
          assert.equal(url, "https://github.com/esm-dev/esm.sh/releases/download/v0.1.1/cli-${platform}-${arch}${platform === "win32" ? ".exe" : ""}.gz");
          return new Response(body);
        };
        await assert.rejects(download());
        body = gzipSync("");
        await assert.rejects(download(), /Empty CLI download/);
        assert.ok(!existsSync(cached) && !existsSync(cached + "." + process.pid));

        body = gzipSync("working");
        process.argv.push("esm.sh", "--version");
        let runs = 0;
        childProcess.spawn = (path, args) => {
          runs++;
          assert.equal(path, cached);
          assert.deepEqual(args, ["--version"]);
          assert.equal(readFileSync(path, "utf8"), "working");
          const child = new EventEmitter();
          child.pid = 1;
          setImmediate(() => child.emit("exit", 0));
          return child;
        };
        syncBuiltinESMExports();
        await import("./${pkg.bin["esm.sh"]}");
        await import("./${pkg.bin["esm.sh"]}?retry");
        assert.equal(runs, 2);
        assert.equal(calls, 3);

        rmSync(cached);
        await import("./install.mjs");
        assert.equal(readFileSync(cached, "utf8"), "working");
        await import("./${pkg.bin["esm.sh"]}?installed");
        assert.equal(runs, 3);
        assert.equal(calls, 4);
      `], { cwd, encoding: "utf8" });
      expect(result.status, result.stderr).toBe(0);
    });
  }
}

test("postinstall uses the native package, preserves the exit status, and forwards signals", async () => {
  const cwd = fixture("native");
  const dir = join(cwd, "node_modules", "@esm.sh", `cli-${process.platform}-${process.arch}`, "bin");
  mkdirSync(dir, { recursive: true });
  const ext = process.platform === "win32" ? ".exe" : "";
  cpSync(process.execPath, join(dir, "esm.sh" + ext));
  const [node, script] = pkg.scripts.postinstall.split(" ");
  const install = spawnSync(node, [script], { cwd, encoding: "utf8" });
  expect(install.status, install.stderr).toBe(0);
  const command = join(cwd, pkg.bin["esm.sh"]);
  const args = ["-e", "process.exit(23)"];
  // Yarn runs .mjs commands with Node even when the file is executable.
  expect(spawnSync(node, [command, ...args], { cwd }).status).toBe(23);
  if (!ext) expect(spawnSync(command, args, { cwd }).status).toBe(23);
  if (ext) return;
  const launcher = spawn(node, [command, "-e", "console.log(process.pid); setInterval(() => {}, 1000)"], { cwd });
  const pid = Number(await new Promise((resolve) => launcher.stdout.once("data", resolve)));
  launcher.kill("SIGTERM");
  await new Promise((resolve) => launcher.once("exit", resolve));
  expect(() => process.kill(pid, 0)).toThrow();
});
