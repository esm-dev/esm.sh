import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";

test("HMR reconnects with one heartbeat and reloads after downtime", () => {
  const sockets = [];
  const heartbeats = new Set();
  const retries = [];
  let reloads = 0;
  class Socket extends EventTarget {
    static OPEN = 1;
    readyState = Socket.OPEN;
    sent = [];
    constructor() {
      super();
      sockets.push(this);
    }
    send(message) {
      this.sent.push(message);
    }
  }
  const source = readFileSync(new URL("internal/hmr.js", import.meta.url), "utf8");
  runInNewContext(source.replace(/^export (default )?/gm, "") + '\nwatch("/index.js", reload);', {
    WebSocket: Socket,
    location: { reload: () => reloads++ },
    setInterval: (fn) => { heartbeats.add(fn); return fn; },
    clearInterval: (fn) => heartbeats.delete(fn),
    setTimeout: (fn) => retries.push(fn),
  });
  for (let i = 0; i < 2; i++) {
    const socket = sockets[i];
    socket.dispatchEvent(new Event("open"));
    expect(heartbeats.size).toBe(1);
    for (const tick of heartbeats) tick();
    expect(socket.sent).toEqual(["watch:/index.js", "ping"]);
    socket.dispatchEvent(new Event("close"));
    expect(heartbeats.size).toBe(0);
  }
  sockets[2].dispatchEvent(new Event("close"));
  expect(retries).toHaveLength(1);
  retries[0]();
  sockets[3].dispatchEvent(new Event("open"));
  expect(reloads).toBe(1);
  expect(heartbeats.size).toBe(0);
});
