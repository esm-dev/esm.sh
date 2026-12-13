#!/usr/bin/env node

import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { cached, download, nativeBinary } from "./binary.mjs";

const args = process.argv.slice(2);
try {
  execFileSync(existsSync(cached) ? cached : nativeBinary(), args, { stdio: "inherit" });
} catch (err) {
  // Never run a failed command twice.
  if (typeof err.status === "number" || err.signal) {
    process.exit(err.status || 1);
  }
  try {
    execFileSync(await download(), args, { stdio: "inherit" });
  } catch (err) {
    console.error("[esm.sh] Failed to run esm.sh:", err.message);
    process.exit(err.status || 1);
  }
}
