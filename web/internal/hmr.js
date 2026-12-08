const registry = new Map();
const watchers = new Map();
const messageQueue = [];
const keepAliveTimeout = 30_000;
const reload = () => location.reload();

/** @type { WebSocket | null } */
let ws = null;

/** connect to the dev server */
function connect(recoveryMode) {
  const wsUrl = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/@hmr-ws`;
  const socket = new WebSocket(wsUrl);
  const ping = (callback) => {
    setTimeout(() => {
      const ws = new WebSocket(wsUrl);
      ws.addEventListener("open", callback);
      ws.addEventListener("error", () => {
        ping(callback);
      });
    }, 500);
  };
  const keepAlive = () => {
    if (ws?.readyState === WebSocket.OPEN) {
      ws.send("ping");
      setTimeout(keepAlive, keepAliveTimeout);
    }
  };
  const colors = {
    modify: "#056CF0",
    create: "#20B44B",
    remove: "#F00C08",
  };

  socket.addEventListener("open", () => {
    ws = socket;
    if (recoveryMode) {
      for (const id of watchers.keys()) {
        socket.send("watch:" + id);
      }
    } else {
      messageQueue.splice(0, messageQueue.length).forEach((msg) => socket.send(msg));
    }
    setTimeout(keepAlive, keepAliveTimeout);
    console.log("%c[HMR]", "color:#999", "listening for file changes...");
  });

  socket.addEventListener("close", () => {
    if (ws !== null) {
      ws = null;
      console.log("[HMR] closed.");
      connect(true);
    } else {
      ping(() => location.reload());
    }
  });

  socket.addEventListener("message", ({ data }) => {
    if (typeof data === "string") {
      const command = data.split(":");
      if (command[0] in colors) {
        const [kind, id] = command;
        console.log(
          `%c[HMR] %c${kind}`,
          "color:#999",
          `color:${colors[kind]}`,
          `${JSON.stringify(id)}`,
        );
        watchers.get(id)?.forEach((cb) => cb(kind, id));
        watchers.get("*")?.forEach((cb) => cb(kind, id));
      } else if (command[0] === "error") {
        console.error("[HMR]", command.slice(1).join(":"));
      }
    }
  });
}

/** send message to the dev server */
function sendMessage(msg) {
  if (ws?.readyState === WebSocket.OPEN) {
    ws.send(msg);
  } else {
    messageQueue.push(msg);
  }
}

/** watch for file changes */
function watch(id, callback) {
  if (typeof id === "string" && typeof callback === "function") {
    if (watchers.has(id)) {
      const callbacks = watchers.get(id);
      const i = callbacks.indexOf(reload);
      if (i >= 0) {
        callbacks.splice(i, 1);
      }
      callbacks.push(callback);
    } else {
      watchers.set(id, [callback]);
      if (id !== "*") {
        sendMessage("watch:" + id);
      }
    }
  }
}

/** HotContext class */
class HotContext {
  #url;
  #locked = false;
  constructor(url) {
    this.#url = url;
  }
  get locked() {
    return this.#locked;
  }
  lock() {
    this.#locked = true;
  }
  accept(callback) {
    if (this.#locked) {
      return;
    }
    let current = this.#url;
    let pending = Promise.resolve();
    watch(decodeURIComponent(this.#url.pathname), (kind) => {
      if (kind === "remove") {
        location.reload();
      } else {
        const url = new URL(this.#url);
        url.searchParams.set("t", Date.now().toString(36));
        pending = pending.then(async () => {
          const previous = await import(current.href);
          const next = await import(url.href);
          await callback?.(next, previous);
          current = url;
        }).catch(err => console.error("[HMR]", err));
      }
    });
  }
  watch(maybeUrl, callback) {
    if (this.#locked) {
      return;
    }
    if (typeof maybeUrl === "function") {
      callback = maybeUrl;
      maybeUrl = undefined;
    }
    if (maybeUrl === "*") {
      watch("*", callback);
    } else if (maybeUrl) {
      watch(decodeURIComponent(new URL(maybeUrl, location).pathname), callback);
    } else {
      watch(decodeURIComponent(this.#url.pathname), callback);
    }
  }
}

/** create a hot context */
export default function createHotContext(url) {
  url = new URL(url, location);
  let ctx = registry.get(url.pathname);
  if (ctx) {
    ctx.lock();
    return ctx;
  }
  ctx = new HotContext(url);
  registry.set(url.pathname, ctx);
  watch(decodeURIComponent(url.pathname), reload);
  return ctx;
}

export function canRefresh(previous, next, isComponent) {
  const keys = Object.keys(previous);
  return keys.length === Object.keys(next).length && keys.every(key =>
    Object.hasOwn(next, key) && (Object.is(previous[key], next[key]) || (isComponent(previous[key]) && isComponent(next[key])))
  );
}

function updateStyles(paths) {
  let updated = false;
  for (const link of document.querySelectorAll("link[rel=stylesheet]")) {
    const url = new URL(link.href);
    if (url.origin === location.origin && paths.includes(decodeURIComponent(url.pathname))) {
      url.searchParams.set("t", Date.now());
      link.href = url.href;
      updated = true;
    }
  }
  return updated;
}

export function watchFiles(entry, files, tailwind) {
  if (!watchers.has(entry)) watch(entry, reload);
  if (tailwind?.length) {
    watch("*", (_, name) => {
      if (/\.(?:[jt]sx?|mjs|vue|svelte)$/.test(name)) updateStyles(tailwind);
    });
  }
  for (const file of files) {
    const pathname = "/" + file;
    if (!file.endsWith(".css")) {
      if (!watchers.has(pathname)) watch(pathname, reload);
      continue;
    }
    watch(pathname, () => {
      if (!updateStyles([pathname])) location.reload();
    });
  }
}

connect();
