#!/usr/bin/env -S deno run --allow-run --allow-read --allow-write --allow-net

async function stat(path: string) {
  try {
    return await Deno.stat(path);
  } catch (err) {
    if (!(err instanceof Deno.errors.NotFound)) throw err;
  }
}

if (import.meta.main) {
  Deno.chdir(new URL("../", import.meta.url));
  const tests = Deno.args.filter((arg) => !arg.startsWith("-"));
  const selected = tests.length > 0;
  if (selected) {
    for (const name of tests) {
      if (!(await stat(`test/${name}`))?.isDirectory) {
        console.error(`Test directory "${name}" not found.`);
        Deno.exit(1);
      }
    }
  } else {
    for await (const entry of Deno.readDir("./test")) {
      if (
        entry.isDirectory && !entry.name.startsWith("_") &&
        !entry.name.startsWith(".")
      ) {
        tests.push(entry.name);
      }
    }
    tests.sort();
  }

  // Never reuse a running server or remove a developer's storage.
  Deno.listen({ port: 8080 }).close();
  const workDir = await Deno.makeTempDir({ prefix: "esm.sh-test-" });
  const shutdown = new AbortController();
  let server: Deno.ChildProcess | undefined;
  try {
    const binary = workDir + "/esmd";
    const config = workDir + "/config.json";
    const build = await new Deno.Command("go", {
      args: ["build", "-tags", "debug", "-o", binary, "server/esmd/main.go"],
    }).spawn().status;
    if (!build.success) throw new Error(`Server build failed (${build.code})`);
    await Deno.writeTextFile(
      config,
      JSON.stringify({
        port: 8080,
        workDir,
        storage: { type: "fs", endpoint: workDir + "/storage" },
      }),
    );
    server = new Deno.Command(binary, {
      args: ["--config", config],
      signal: shutdown.signal,
      stdout: Deno.args.includes("-q") ? "null" : "inherit",
    }).spawn();
    const signal = AbortSignal.timeout(15000);
    let stopped = false;
    server.status.then(() => {
      stopped = true;
    });
    while (true) {
      if (stopped) throw new Error("Server exited before startup");
      signal.throwIfAborted();
      try {
        const res = await fetch("http://localhost:8080/status.json", {
          signal,
        });
        if ((await res.json()).version === "DEV") break;
      } catch {
        // The server may still be starting.
      }
      await new Promise((resolve) => setTimeout(resolve, 100));
    }

    const start = Date.now();
    for (const name of tests) {
      const dir = `test/${name}/`;
      const args = [
        "test",
        "-A",
        "--unstable-fs",
        "--check",
        "--no-lock",
        "--reload=http://localhost:8080",
        "--location=http://0.0.0.0/",
        "-q",
      ];
      if (await stat(dir + "deno.json")) {
        args.push("--config", dir + "deno.json");
      }
      args.push(dir);
      for (let attempt = 0;; attempt++) {
        console.log(`\n[test ${name}]`);
        if (stopped) throw new Error("Server stopped during tests");
        const result = await new Deno.Command(Deno.execPath(), {
          args,
          env: { ESM_TEST_DIR: workDir },
        }).spawn().status;
        if (result.success) break;
        if (selected || attempt > 0) {
          throw new Error(`Test failed: ${name} (${result.code})`);
        }
        console.log("Retrying...");
        await new Promise((resolve) => setTimeout(resolve, 500));
      }
    }
    const seconds = Math.ceil((Date.now() - start) / 1000);
    console.log("Heap usage:");
    await new Deno.Command("go", {
      args: ["tool", "pprof", "-top", "http://localhost:8080/debug/pprof/heap"],
      env: { PPROF_TMPDIR: workDir },
    }).spawn().status;
    console.log(
      `Done! Total time spent: ${Math.floor(seconds / 60)}m${seconds % 60}s`,
    );
  } finally {
    shutdown.abort();
    await server?.status;
    await Deno.remove(workDir, { recursive: true });
  }
}
