#!/usr/bin/env node

import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { cached, download, nativeBinary } from "./binary.mjs";

const args = process.argv.slice(2);
const signals = ["SIGINT", "SIGTERM", "SIGHUP"];

// Resolves with the exit code. Rejects only if the binary did not start, so a failed command never runs twice.
const run = (path) =>
  new Promise((resolve, reject) => {
    const child = spawn(path, args, { stdio: "inherit" });
    // A signal sent to this launcher must stop the binary too.
    const forward = (signal) => child.kill(signal);
    for (const signal of signals) process.on(signal, forward);
    const settle = (fn, value) => {
      for (const signal of signals) process.off(signal, forward);
      fn(value);
    };
    child.on("error", (err) => child.pid === undefined && settle(reject, err));
    child.on("exit", (code) => settle(resolve, code ?? 1));
  });

try {
  process.exitCode = await run(existsSync(cached) ? cached : nativeBinary());
} catch {
  try {
    process.exitCode = await run(await download());
  } catch (err) {
    console.error("[esm.sh] Failed to run esm.sh:", err.message);
    process.exitCode = 1;
  }
}
