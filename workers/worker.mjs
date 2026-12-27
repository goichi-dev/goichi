import "./wasm_exec.js";
import * as runtime from "cloudflare:workers";
import module from "./app.wasm";

const noBody = new Set([101, 204, 205, 304]);

// Every request gets a Go program of its own. Timers and streams belong to the
// request that made them: with one program for all, a client that leaves takes
// the timers other requests wait on with it.
function start(env, warming = false) {
  const app = {};
  globalThis.goichi = { env, warming, ready: (handle, maxBody) => Object.assign(app, { handle, maxBody }) };
  const go = new Go();
  if (warming) outsideRequest(go);
  // What the engine throws, such as a stack overflow, comes out of here and not
  // out of run. The program cannot go on after it.
  const resume = go._resume;
  app.ended = new Promise((ended) => {
    go._resume = function () {
      try {
        resume.call(go);
      } catch (error) {
        console.error("goichi: the program ended:", error);
        ended();
      }
    };
    go.run(new WebAssembly.Instance(module, go.importObject)).then(ended, (error) => {
      console.error("goichi: the program ended:", error);
      ended();
    });
  });
  if (!app.handle) throw new Error("goichi: main has to reach workers.Serve without waiting");
  return app;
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

function tooLarge() {
  return Response.json({ error: "request body too large" }, { status: 413 });
}

// The Go program ended before it answered: a panic outside the handler or a stack
// overflow, which nothing in Go can recover. The reason is in the log.
function crashed() {
  return Response.json({ error: "internal server error" }, { status: 500 });
}

async function read(request, maxBody) {
  if (!request.body) return null;
  if (Number(request.headers.get("content-length")) > maxBody) return undefined;
  const chunks = [];
  let size = 0;
  for await (const chunk of request.body) {
    size += chunk.length;
    if (size > maxBody) return undefined;
    chunks.push(chunk);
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
  const headers = new Headers();
  for (const line of head.split("\n")) {
    const at = line.indexOf(":");
    if (at > 0) headers.append(line.slice(0, at), line.slice(at + 1));
  }
  if (next) {
    body = new ReadableStream({
      pull: (c) =>
        Promise.race([
          new Promise((done) =>
            next((chunk) => {
              if (chunk) c.enqueue(chunk);
              else c.close();
              done();
            }),
          ),
          app.ended.then(() => c.error(new Error("the answer broke off"))),
        ]),
      cancel: () => stop(),
    });
  }
  return new Response(noBody.has(status) || method === "HEAD" ? null : body, { status, headers });
}

warm();

export default {
  async fetch(request, env) {
    const app = start(env);
    const body = await read(request, app.maxBody);
    if (body === undefined) return tooLarge();
    const url = new URL(request.url);
    let head = "";
    for (const [key, value] of request.headers) head += key + ":" + value + "\n";
    const answer = new Promise((resolve) =>
      app.handle(request.method, url.pathname + url.search, url.host, url.protocol.slice(0, -1),
        request.headers.get("cf-connecting-ip") ?? "", head, body, (...a) => resolve(respond(app, request.method, ...a))),
    );
    return Promise.race([answer, app.ended.then(crashed)]);
  },
};
