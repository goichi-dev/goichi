import "./wasm_exec.js";
import * as runtime from "cloudflare:workers";
import module from "./app.wasm";

const noBody = new Set([101, 204, 205, 304]);

// How much memory the programs that wait for a request may hold together, and how
// large one of them may have grown. A Worker has 128 MB for everything.
const maxIdleMemory = 64 << 20;
const maxMemory = 32 << 20;
// How much of a body is asked for at first and at most.
const firstPiece = 16 << 10;
const piece = 256 << 10;
const readTimeout = 60_000;

const joinHeader = "goichi-connection";

// The programs that answered a request and have nothing left to do.
const idle = [];
let idleMemory = 0;

// Config.MaxRequestBodySize, once a program has told it.
let maxBody;

// A Go program answers one request at a time. Timers and streams belong to the
// request that made them: with one program for all, a client that leaves takes
// the timers other requests wait on with it.
function start(env, warming = false) {
  const app = { over: false, holds: 0, end: () => {}, worked: () => {} };
  globalThis.goichi = { env, warming, ready: (functions) => Object.assign(app, functions), ...services(app, env) };
  const go = new Go();
  if (warming) outsideRequest(go);
  const over = () => {
    app.over = true;
    app.end();
    app.worked();
  };
  const failed = (error) => {
    console.error("goichi: the program ended:", error);
    over();
  };
  const exit = go.exit;
  go.exit = (code) => {
    exit.call(go, code);
    over();
  };
  // What the engine throws, such as a stack overflow, comes out of here and not
  // out of run. The program cannot go on after it.
  const resume = go._resume;
  go._resume = function () {
    try {
      resume.call(go);
    } catch (error) {
      failed(error);
    }
  };
  app.go = go;
  go.run(new WebAssembly.Instance(module, go.importObject)).catch(failed);
  // This promise belongs to the request that started the program, and the
  // program may end in another one.
  go._resolveExitPromise = () => {};
  if (!app.handle) throw new Error("goichi: main has to reach workers.Serve without waiting");
  maxBody = app.maxBody;
  return app;
}

// What a program asks of the runtime. What throws in here reaches it as an error.
function services(app, env) {
  return {
    // later keeps the event alive for work that starts when its answer is out.
    later() {
      if (!app.ctx) throw new Error("no request is being answered");
      const worked = new Promise((resolve) => (app.worked = resolve));
      app.holds++;
      app.ctx.waitUntil(worked.then(() => drop(app)));
    },
    worked: () => app.worked(),
    async limit(name, key) {
      if (typeof env[name]?.limit !== "function") return undefined;
      return (await env[name].limit({ key })).success;
    },
    async asset(name, method) {
      if (typeof env[name]?.fetch !== "function") return undefined;
      const { url, headers } = app.request;
      return answered(await env[name].fetch(new Request(url, { method, headers, redirect: "manual" })));
    },
    async put(name, key, data, contentType) {
      const bucket = bucketOf(env, name);
      if (!bucket) return undefined;
      await bucket.put(key, data, { httpMetadata: { contentType } });
      return true;
    },
    async read(name, key, limit) {
      const bucket = bucketOf(env, name);
      if (!bucket) return undefined;
      const object = await bucket.get(key);
      if (!object) return null;
      if (object.size > limit) throw new Error(`the object has ${object.size} bytes, more than ${limit}`);
      return new Uint8Array(await object.arrayBuffer());
    },
    async remove(name, keys) {
      const bucket = bucketOf(env, name);
      if (!bucket) return undefined;
      await bucket.delete(keys);
      return true;
    },
    async enqueue(name, bodies) {
      if (typeof env[name]?.sendBatch !== "function") return undefined;
      await env[name].sendBatch(bodies.map((body) => ({ body: JSON.parse(body), contentType: "json" })));
      return true;
    },
    upgrades: () => app.request?.headers.get("upgrade")?.toLowerCase() === "websocket",
    async connect(name, room, tags, until) {
      const hub = hubOf(env, name, room);
      if (!hub) return undefined;
      const headers = { upgrade: "websocket", [joinHeader]: encodeURIComponent(JSON.stringify({ tags, until })) };
      app.socket = (await hub.fetch("https://hub/", { headers })).webSocket;
      if (!app.socket) throw new Error("the room took no connection");
      return true;
    },
    async order(name, room, tags, text) {
      const hub = hubOf(env, name, room);
      return hub && (await hub.order(tags, text));
    },
    async object(name, key, headOnly) {
      const bucket = bucketOf(env, name);
      if (!bucket) return undefined;
      const object = await (headOnly ? bucket.head(key) : bucket.get(key));
      if (!object) return null;
      const headers = new Headers({ "content-type": "application/octet-stream" });
      object.writeHttpMetadata(headers);
      headers.set("etag", object.httpEtag);
      return { head: linesOf(headers), body: object.body };
    },
    fetch(url, method, head, body, limit) {
      const control = new AbortController();
      const answer = call(url, { method, head, body, signal: control.signal }, limit);
      return { answer, stop: () => control.abort() };
    },
    async pbkdf2(password, salt, iterations) {
      const key = await crypto.subtle.importKey("raw", password, "PBKDF2", false, ["deriveBits"]);
      return new Uint8Array(await crypto.subtle.deriveBits({ name: "PBKDF2", hash: "SHA-256", salt, iterations }, key, 256));
    },
  };
}

function bucketOf(env, name) {
  return typeof env[name]?.createMultipartUpload === "function" ? env[name] : undefined;
}

function hubOf(env, name, room) {
  return typeof env[name]?.idFromName === "function" ? env[name].get(env[name].idFromName(room)) : undefined;
}

// answered takes an answer apart. The runtime hands out its body unpacked.
function answered(response) {
  return { status: response.status, head: linesOf(response.headers, ["content-length", "content-encoding"]), body: response.body };
}

function linesOf(headers, without = []) {
  let head = "";
  for (const [key, value] of headers) {
    if (!without.includes(key)) head += key + ":" + value + "\n";
  }
  return head;
}

async function call(url, { method, head, body, signal }, limit) {
  const stopped = new Promise((_, fail) => signal.addEventListener("abort", () => fail(new Error("stopped"))));
  const answer = (async () => {
    const got = answered(await fetch(url, { method, headers: headersOf(head), body, signal, redirect: "manual", cache: "no-store" }));
    return { ...got, body: await collect(got.body, limit) };
  })();
  return Promise.race([answer, stopped]);
}

function headersOf(head) {
  const headers = new Headers();
  for (const line of head.split("\n")) {
    const at = line.indexOf(":");
    if (at > 0) headers.append(line.slice(0, at), line.slice(at + 1));
  }
  return headers;
}

// An event holds its program, and so does the work it left for later. The program is free
// for another event when the last hold is gone, which happens once: released twice it
// would answer two requests at a time and mix them up.
function drop(app) {
  if (--app.holds === 0) release(app);
}

// finish lets a program do what it was asked to do later, once the answer has gone to
// the runtime.
function finish(app) {
  if (!app.over && app.waits()) {
    app.holds++;
    setTimeout(() => {
      app.work();
      drop(app);
    }, 0);
  }
  drop(app);
}

// release keeps a program for the next request, if it is done with this one: no
// goroutine still runs and no timer is set.
function release(app) {
  if (app.over || app.streams || !app.clean()) return;
  // A timer that was stopped stays set on this side until the runtime looks again,
  // which it does when it is woken without an event.
  app.go._resume();
  if (app.over || app.go._scheduledTimeouts.size > 0) return;
  const memory = app.go._inst.exports.mem.buffer.byteLength;
  if (memory > maxMemory || idleMemory + memory > maxIdleMemory) return;
  app.end = app.worked = () => {};
  app.ctx = app.request = app.socket = undefined;
  app.memory = memory;
  idleMemory += memory;
  idle.push(app);
}

// take returns a program for one event, which holds it.
function take(env) {
  const app = idle.pop();
  if (app) idleMemory -= app.memory;
  const taken = app ?? start(env);
  taken.holds++;
  return taken;
}

// Outside a request a Worker has no clock, no timers and no random numbers. The
// program that runs there answers nobody and is thrown away.
function outsideRequest(go) {
  const runtime = go.importObject.gojs;
  let now = 1n;
  runtime["runtime.nanotime1"] = (sp) => go.mem.setBigInt64((sp >>> 0) + 8, (now += 1000n), true);
  runtime["runtime.getRandomData"] = () => {};
  runtime["runtime.scheduleTimeoutEvent"] = () => {};
  runtime["runtime.clearTimeoutEvent"] = () => {};
}

// The engine compiles a function when it is first called, which costs the first
// request of a Worker ten times the CPU of the next. This does it while the
// Worker starts.
function warm() {
  try {
    const app = start(runtime.env ?? {}, true);
    const body = new TextEncoder().encode('{"name":"goichi","count":1}');
    const head = "accept:*/*\ncontent-type:application/json\n";
    app.handle("POST", "/", "localhost", "https", "", head, body, () => {});
  } catch (error) {
    console.warn("goichi: the first request will be slow:", error);
  }
}

function refused(status, error) {
  return Response.json({ error }, { status });
}

// The Go program ended before it answered: a panic outside the handler or a stack
// overflow, which nothing in Go can recover. The reason is in the log.
function crashed() {
  return Response.json({ error: "internal server error" }, { status: 500 });
}

// read returns the body of a request, or the answer to one whose body cannot be had.
async function read(request) {
  const length = request.headers.get("content-length");
  let timer;
  const late = new Promise((resolve) => (timer = setTimeout(resolve, readTimeout, refused(408, "request timeout"))));
  try {
    const body = request.body && Number(length) > maxBody ? undefined : await Promise.race([collect(request.body, maxBody, length), late]);
    return body === undefined ? refused(413, "request body too large") : body;
  } catch {
    return refused(400, "could not read request body");
  } finally {
    clearTimeout(timer);
  }
}

// collect reads a stream to its end: null when there is none, undefined when it holds
// more than max bytes. It asks for large pieces, as each one costs CPU, once a small one was
// full: the memory for a piece is taken before anything arrives.
async function collect(stream, max, length) {
  if (!stream) return null;
  const reader = stream.getReader({ mode: "byob" });
  const chunks = [];
  let size = 0;
  const told = Number.parseInt(length);
  let want = told >= 0 && told < firstPiece ? told + 1 : firstPiece;
  for (;;) {
    const { value } = await reader.readAtLeast(want, new Uint8Array(want));
    const got = value?.length ?? 0;
    size += got;
    if (size > max) {
      reader.cancel().catch(() => {});
      return undefined;
    }
    if (got > 0) chunks.push(value);
    if (got < want) break;
    want = Math.min(Math.max(want, firstPiece) * 4, piece);
  }
  if (chunks.length === 1) return chunks[0];
  const body = new Uint8Array(size);
  let at = 0;
  for (const chunk of chunks) {
    body.set(chunk, at);
    at += chunk.length;
  }
  return body;
}

function respond(app, method, status, head, body, next, stop) {
  const headers = headersOf(head);
  if (status === 101) return new Response(null, { status, headers, webSocket: app.socket });
  if (next) {
    app.streams = true;
    body = new ReadableStream({
      pull: (c) =>
        new Promise((done, fail) => {
          app.end = () => fail(new Error("the answer broke off"));
          if (app.over) return app.end();
          next((chunk) => {
            if (chunk) c.enqueue(chunk);
            else c.close();
            done();
          });
        }),
      cancel: () => stop(),
    });
  }
  // A body with a Content-Encoding is packed already. The runtime would do it once more.
  const encodeBody = headers.has("content-encoding") ? "manual" : "automatic";
  return new Response(noBody.has(status) || method === "HEAD" ? null : body, { status, headers, encodeBody });
}

// run has a program do what no request asked for, and throws when that failed.
async function run(env, ctx, begin) {
  const app = take(env);
  app.ctx = ctx;
  try {
    await new Promise((resolve, reject) => {
      app.end = () => reject(new Error("goichi: the program ended"));
      begin(app, (failed) => (failed ? reject(new Error(failed)) : resolve()));
    });
  } finally {
    finish(app);
  }
}

function close(socket, code, reason) {
  try {
    socket.close(code, reason);
  } catch {}
}

// GoichiHub is the room of a workers.Hub. No Go program runs in it.
export class GoichiHub extends runtime.DurableObject {
  constructor(state, env) {
    super(state, env);
    state.setWebSocketAutoResponse(new WebSocketRequestResponsePair("ping", "pong"));
  }

  fetch(request) {
    const { tags, until } = JSON.parse(decodeURIComponent(request.headers.get(joinHeader)));
    const { 0: client, 1: server } = new WebSocketPair();
    this.ctx.acceptWebSocket(server, [...new Set(tags)]);
    server.serializeAttachment(until);
    return new Response(null, { status: 101, webSocket: client });
  }

  // order sends text, or closes the connections when there is none.
  order(tags, text) {
    const found = tags ? tags.flatMap((tag) => this.ctx.getWebSockets(tag)) : this.ctx.getWebSockets();
    let count = 0;
    for (const socket of new Set(found)) {
      const until = socket.deserializeAttachment();
      if (until !== null && !(until > Date.now())) {
        close(socket, 4001, "expired");
        continue;
      }
      try {
        if (text === null) socket.close(4001, "disconnected");
        else socket.send(text);
        count++;
      } catch {
        close(socket, 1011, "send failed");
      }
    }
    return count;
  }

  webSocketMessage() {}

  webSocketClose(socket, code) {
    close(socket, code >= 3000 && code < 5000 ? code : 1000, "closed");
  }

  webSocketError(socket) {
    close(socket, 1011, "error");
  }
}

warm();

export default {
  async fetch(request, env, ctx) {
    if (maxBody === undefined) drop(take(env));
    // A program has 10 MB or so of the memory of the Worker: a client that is slow with its
    // body gets one when the body is there.
    const body = await read(request);
    if (body instanceof Response) return body;
    const app = take(env);
    const url = new URL(request.url);
    let head = "";
    for (const [key, value] of request.headers) head += key + ":" + value + "\n";
    app.ctx = ctx;
    app.request = request;
    const response = await new Promise((resolve) => {
      app.end = () => resolve(crashed());
      app.handle(request.method, url.pathname + url.search, url.host, url.protocol.slice(0, -1),
        request.headers.get("cf-connecting-ip") ?? "", head, body, (status, head, body, next, stop) => {
          try {
            resolve(respond(app, request.method, status, head, body, next, stop));
          } catch (error) {
            console.error("goichi: the answer cannot be sent:", error);
            stop?.();
            resolve(crashed());
          }
        });
    });
    finish(app);
    return response;
  },

  async scheduled(event, env, ctx) {
    await run(env, ctx, (app, done) => app.scheduled(event.cron, event.scheduledTime, done));
  },

  async queue(batch, env, ctx) {
    for (const message of batch.messages) {
      try {
        const body = JSON.stringify(message.body) ?? "null";
        await run(env, ctx, (app, done) => app.message(batch.queue, message.id, message.attempts, message.timestamp.getTime(), body, done));
        message.ack();
      } catch (error) {
        message.retry();
      }
    }
  },
};
