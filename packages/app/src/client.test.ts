import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { calls, configure, db, openMenu, postInteraction, routine, runAgent, useTransport, watchQuery } from "./index.ts";
import { PROTOCOL_VERSION, type RequestMessage, type RunState, interactionRequestProblem, menuRequestProblem } from "./protocol.ts";
import { OpenSealAppError, type HostWindow, type Transport, frameTransport, httpTransport } from "./transport.ts";

afterEach(() => useTransport(undefined));

function fakeTransport(handler: (method: string, params: any) => unknown, live = true) {
  const listeners = new Map<string, Set<(data: any) => void>>();
  const transport: Transport = {
    live,
    request: async (method, params) => handler(method, params) as any,
    subscribe(event, listener) {
      const set = listeners.get(event) || new Set();
      set.add(listener as any);
      listeners.set(event, set);
      return () => { set.delete(listener as any); };
    },
  };
  return { transport, emit: (event: string, data: unknown) => listeners.get(event)?.forEach(listener => listener(data)) };
}

test("runAgent starts a run and resolves when an update finishes it", async () => {
  const requests: string[] = [];
  const fake = fakeTransport((method, params) => {
    requests.push(method);
    if (method === "run.start") return { runId: "run-1", status: "running" };
    return { runId: params.runId, status: "running" };
  });
  useTransport(fake.transport, { pollMs: 10_000 });
  const run = await runAgent({ message: "Research NVDA", values: { ticker: "NVDA" } });
  const seen: string[] = [];
  run.onUpdate(state => seen.push(state.status));
  fake.emit("run.updated", { runId: "other", status: "completed" });
  fake.emit("run.updated", { runId: "run-1", status: "completed", summary: "Done" });
  fake.emit("run.updated", { runId: "run-1", status: "failed" });
  const final = await run.done();
  assert.equal(final.summary, "Done");
  assert.deepEqual(seen, ["completed"]);
  assert.deepEqual(requests, ["run.start"]);
});

test("runAgent sends a trimmed label and refuses a long one", async () => {
  const sent: unknown[] = [];
  const fake = fakeTransport((method, params) => {
    sent.push(params);
    return { runId: "run-3", status: "completed" };
  });
  useTransport(fake.transport, { pollMs: 10_000 });
  await runAgent({ message: "Rebuild the board now.", label: " Rebuild now " });
  assert.deepEqual(sent, [{ message: "Rebuild the board now.", label: "Rebuild now" }]);
  await assert.rejects(runAgent({ message: "Go", label: "x".repeat(61) }), /at most 60 characters/);
  assert.equal(sent.length, 1);
});

test("runAgent polls when no update event arrives", async () => {
  let reads = 0;
  const fake = fakeTransport(method => {
    if (method === "run.start") return { runId: "run-2", status: "queued" };
    reads += 1;
    return { runId: "run-2", status: reads >= 2 ? "completed" : "running" } satisfies RunState;
  });
  useTransport(fake.transport, { pollMs: 1 });
  const run = await runAgent({ message: "Refresh" });
  assert.equal((await run.done()).status, "completed");
  assert.equal(reads, 2);
});

test("runAgent rejects an empty message before contacting OpenSeal", async () => {
  useTransport(fakeTransport(() => { throw new Error("should not be called"); }).transport);
  await assert.rejects(runAgent({ message: "  " }), (error: unknown) => error instanceof OpenSealAppError && error.code === "invalid_request");
});

test("calls outside OpenSeal explain how to configure", async () => {
  await assert.rejects(db.query("SELECT 1"), (error: unknown) => error instanceof OpenSealAppError && error.code === "not_available");
});

test("db.query and db.exec send SQL with params and return rows and changes", async () => {
  const sent: unknown[] = [];
  useTransport(fakeTransport((method, params) => {
    sent.push([method, params]);
    return method === "db.query" ? { rows: [{ id: 1, title: "a" }] } : { changes: 2 };
  }).transport);
  assert.deepEqual(await db.query<{ id: number; title: string }>("SELECT id, title FROM item WHERE done = ?", [false]), [{ id: 1, title: "a" }]);
  assert.deepEqual(await db.exec("DELETE FROM item; DELETE FROM tag;"), { changes: 2 });
  assert.deepEqual(sent, [
    ["db.query", { sql: "SELECT id, title FROM item WHERE done = ?", params: [false] }],
    ["db.exec", { sql: "DELETE FROM item; DELETE FROM tag;" }],
  ]);
});

test("db refuses empty SQL and non-scalar params before contacting OpenSeal", async () => {
  useTransport(fakeTransport(() => { throw new Error("should not be called"); }).transport);
  const invalid = (error: unknown) => error instanceof OpenSealAppError && error.code === "invalid_request";
  await assert.rejects(db.query("  "), invalid);
  await assert.rejects(db.exec("INSERT INTO item VALUES (?)", [{ a: 1 } as never]), invalid);
  await assert.rejects(db.query("SELECT ?", "x" as never), invalid);
});

test("watchQuery re-runs on db.changed and keeps only the newest answer", async () => {
  let calls = 0;
  const answers: Array<(rows: unknown) => void> = [];
  const fake = fakeTransport(() => { calls += 1; return new Promise(resolve => answers.push(resolve)); });
  useTransport(fake.transport, { pollMs: 1 });
  const seen: unknown[] = [];
  const stop = watchQuery("SELECT count(*) AS n FROM item", [], rows => seen.push(rows));
  answers[0]({ rows: [{ n: 1 }] });
  await new Promise(resolve => setTimeout(resolve, 5));
  fake.emit("db.changed", {});
  fake.emit("db.changed", {});
  answers[2]({ rows: [{ n: 3 }] });
  answers[1]({ rows: [{ n: 2 }] });
  await new Promise(resolve => setTimeout(resolve, 5));
  stop();
  fake.emit("db.changed", {});
  assert.deepEqual(seen, [[{ n: 1 }], [{ n: 3 }]]);
  assert.equal(calls, 3, "a live host pushes changes, so nothing polls");
});

test("watchQuery polls when the host pushes no events", async () => {
  let calls = 0;
  useTransport(fakeTransport(() => ({ rows: [{ n: ++calls }] }), false).transport, { pollMs: 1 });
  const seen: unknown[] = [];
  const stop = watchQuery("SELECT 1 AS n", [], rows => seen.push(rows));
  await new Promise(resolve => setTimeout(resolve, 5));
  stop();
  assert.deepEqual(seen, [[{ n: 1 }]], "polling waits at least five seconds between queries");
});

test("routine.run starts a routine by name and follows its run", async () => {
  const sent: unknown[] = [];
  const fake = fakeTransport((method, params) => {
    sent.push([method, params]);
    return { runId: "run-7", status: "queued" };
  });
  useTransport(fake.transport, { pollMs: 10_000 });
  const run = await routine.run(" refresh ");
  fake.emit("run.updated", { runId: "run-7", status: "completed", summary: "Added 3 rows" });
  assert.equal((await run.done()).summary, "Added 3 rows");
  assert.deepEqual(sent, [["routine.run", { name: "refresh" }]]);
  await assert.rejects(routine.run(" "), (error: unknown) => error instanceof OpenSealAppError && error.code === "invalid_request");
});

function fakeWindow() {
  const handlers = new Set<(event: { source: unknown; data: unknown }) => void>();
  const posted: RequestMessage[] = [];
  const parent = { postMessage: (message: unknown) => { posted.push(message as RequestMessage); } };
  const win: HostWindow = { parent, addEventListener: (_type, handler) => handlers.add(handler), removeEventListener: (_type, handler) => handlers.delete(handler) };
  const deliver = (source: unknown, data: unknown) => handlers.forEach(handler => handler({ source, data }));
  return { win, parent, posted, deliver };
}

test("frame transport sends versioned requests and accepts replies only from the parent", async () => {
  const host = fakeWindow();
  const transport = frameTransport(host.win, 1_000);
  const pending = transport.request("db.query", { sql: "SELECT 1 AS n" });
  const [message] = host.posted;
  assert.equal(message.kind, "openseal-app-request");
  assert.equal(message.version, 2);
  assert.equal(PROTOCOL_VERSION, 2);
  assert.deepEqual(message.params, { sql: "SELECT 1 AS n" });
  host.deliver({}, { kind: "openseal-app-response", version: PROTOCOL_VERSION, id: message.id, ok: true, result: "forged" });
  host.deliver(host.parent, { kind: "openseal-app-response", version: 1, id: message.id, ok: true, result: "wrong version" });
  host.deliver(host.parent, { kind: "openseal-app-response", version: PROTOCOL_VERSION, id: message.id, ok: true, result: { rows: [{ n: 1 }] } });
  assert.deepEqual(await pending, { rows: [{ n: 1 }] });
});

test("frame transport delivers db.changed and drops the removed data.updated event", () => {
  const host = fakeWindow();
  const transport = frameTransport(host.win, 1_000);
  const events: string[] = [];
  transport.subscribe("db.changed", () => events.push("db.changed"));
  host.deliver(host.parent, { kind: "openseal-app-event", version: PROTOCOL_VERSION, event: "data.updated", data: {} });
  host.deliver(host.parent, { kind: "openseal-app-event", version: PROTOCOL_VERSION, event: "db.changed", data: {} });
  assert.deepEqual(events, ["db.changed"]);
});

test("frame transport turns host refusals into typed errors and times out", async () => {
  const host = fakeWindow();
  const transport = frameTransport(host.win, 20);
  const refused = transport.request("run.start", { message: "Go" });
  host.deliver(host.parent, { kind: "openseal-app-response", version: PROTOCOL_VERSION, id: host.posted[0].id, ok: false, error: { code: "not_allowed", message: "Runs are off for this published app." } });
  await assert.rejects(refused, (error: unknown) => error instanceof OpenSealAppError && error.code === "not_allowed" && /published/.test(error.message));
  await assert.rejects(transport.request("run.get", { runId: "r" }), (error: unknown) => error instanceof OpenSealAppError && error.code === "unavailable");
});

test("http transport sends the app key and maps status codes", async () => {
  const calls: Array<{ url: string; init: RequestInit }> = [];
  const responses = [
    new Response(JSON.stringify({ runId: "run-9", status: "queued" }), { status: 200 }),
    new Response(JSON.stringify({ rows: [{ n: 1 }] }), { status: 200 }),
    new Response(JSON.stringify({ runId: "run-10", status: "queued" }), { status: 200 }),
    new Response(JSON.stringify({ error: { message: "Daily credit limit reached." } }), { status: 429 }),
  ];
  const transport = httpTransport({ baseUrl: "https://seal.example/api/apps/v1/", appId: "app-1", appKey: "key-123",
    fetch: (async (url: string, init: RequestInit) => { calls.push({ url, init }); return responses.shift()!; }) as typeof fetch });
  assert.deepEqual(await transport.request("run.start", { message: "Go" }), { runId: "run-9", status: "queued" });
  assert.equal(calls[0].url, "https://seal.example/api/apps/v1/apps/app-1/runs");
  assert.equal((calls[0].init.headers as Record<string, string>).authorization, "Bearer key-123");
  assert.deepEqual(await transport.request("db.query", { sql: "SELECT ? AS n", params: [1] }), { rows: [{ n: 1 }] });
  assert.equal(calls[1].url, "https://seal.example/api/apps/v1/apps/app-1/db/query");
  assert.equal(calls[1].init.method, "POST");
  assert.equal(calls[1].init.body, JSON.stringify({ sql: "SELECT ? AS n", params: [1] }));
  await transport.request("routine.run", { name: "daily refresh" });
  assert.equal(calls[2].url, "https://seal.example/api/apps/v1/apps/app-1/routines/daily%20refresh/runs");
  await assert.rejects(transport.request("run.get", { runId: "run-9" }), (error: unknown) => error instanceof OpenSealAppError && error.code === "limit_reached" && error.message === "Daily credit limit reached.");
});

test("postInteraction sends values and a trimmed summary and returns the stored result", async () => {
  const sent: unknown[] = [];
  const fake = fakeTransport((method, params) => {
    sent.push([method, params]);
    return { id: "int-1", values: params.values, summary: params.summary, createdAt: "2026-10-28T09:00:00Z" };
  });
  useTransport(fake.transport);
  const stored = await postInteraction({ score: 8, of: 10, topic: "times tables" }, { summary: "  Scored 8 out of 10 " });
  assert.deepEqual(sent, [["interaction.post", { values: { score: 8, of: 10, topic: "times tables" }, summary: "Scored 8 out of 10" }]]);
  assert.equal(stored.id, "int-1");
  await postInteraction({ done: true }, { summary: "  " });
  assert.deepEqual(sent[1], ["interaction.post", { values: { done: true } }]);
});

test("postInteraction refuses invalid results before contacting OpenSeal", async () => {
  useTransport(fakeTransport(() => { throw new Error("should not be called"); }).transport);
  const invalid = (error: unknown) => error instanceof OpenSealAppError && error.code === "invalid_request";
  await assert.rejects(postInteraction([1, 2] as never), invalid);
  await assert.rejects(postInteraction(null as never), invalid);
  await assert.rejects(postInteraction(new Date() as never), invalid);
  await assert.rejects(postInteraction({ text: "a".repeat(4 * 1024) }), invalid);
  await assert.rejects(postInteraction({ score: 1 }, { summary: "é".repeat(201) }), invalid);
  await assert.rejects(postInteraction({ score: 1 }, { summary: "line one\nline two" }), invalid);
  await assert.rejects(postInteraction({ score: 1 }, { summary: 8 as never }), invalid);
});

test("interactionRequestProblem accepts the limits exactly", () => {
  const room = 4 * 1024 - JSON.stringify({ t: "" }).length;
  assert.equal(interactionRequestProblem({ values: { t: "a".repeat(room) } }), undefined);
  assert.notEqual(interactionRequestProblem({ values: { t: "a".repeat(room + 1) } }), undefined);
  assert.equal(interactionRequestProblem({ values: {}, summary: "😀".repeat(200) }), undefined);
  assert.notEqual(interactionRequestProblem({ values: {} , summary: "😀".repeat(201) }), undefined);
});

test("only an app in its chat can report results", async () => {
  const transport = httpTransport({ baseUrl: "https://seal.example/api/apps/v1", appId: "app-1", appKey: "key",
    fetch: (async () => { throw new Error("should not be called"); }) as typeof fetch });
  await assert.rejects(transport.request("interaction.post", { values: { score: 1 } }), (error: unknown) => error instanceof OpenSealAppError && error.code === "not_allowed");
});

test("calls pages sessions and transcripts through the host", async () => {
  const requests: Array<[string, any]> = [];
  useTransport(fakeTransport((method, params) => {
    requests.push([method, params]);
    if (method === "calls.list") return { sessions: [{ id: "call-1", conversationId: "chat", kind: "meeting", title: "Courses", status: "ended", startedAt: "2026-12-04T10:00:00Z" }], nextCursor: "c2" };
    return { session: { id: params.callSessionId }, entries: [{ messageId: "m1", sequence: 3, role: "person", text: "hi", at: "2026-12-04T10:00:01Z" }] };
  }).transport);
  const page = await calls.list({ limit: 10 });
  assert.equal(page.sessions[0].title, "Courses");
  const transcript = await calls.transcript(" call-1 ", { afterSequence: 2 });
  assert.equal(transcript.entries[0].text, "hi");
  assert.deepEqual(requests, [["calls.list", { limit: 10 }], ["calls.transcript", { callSessionId: "call-1", afterSequence: 2 }]]);
  await assert.rejects(calls.list({ limit: 500 }), (error: OpenSealAppError) => error.code === "invalid_request");
  await assert.rejects(calls.transcript(" "), (error: OpenSealAppError) => error.code === "invalid_request");
});

test("an exported app reads calls over HTTP", async () => {
  const urls: string[] = [];
  const transport = httpTransport({ baseUrl: "https://example.test/api", appId: "app-1", appKey: "key", fetch: (async (url: string) => {
    urls.push(url);
    return new Response(JSON.stringify({ sessions: [], entries: [] }), { status: 200, headers: { "content-type": "application/json" } });
  }) as typeof fetch });
  await transport.request("calls.list", { cursor: "c2", limit: 5 });
  await transport.request("calls.transcript", { callSessionId: "call/1", afterSequence: 7 });
  assert.deepEqual(urls, ["https://example.test/api/apps/app-1/calls?cursor=c2&limit=5", "https://example.test/api/apps/app-1/calls/call%2F1/transcript?afterSequence=7"]);
});

/** Runs body as if inside a HelloSeal frame with the given selected text. */
async function inFrame(selection: string, body: () => Promise<void>) {
  const global = globalThis as { window?: unknown };
  global.window = { parent: {}, getSelection: () => ({ toString: () => selection }) };
  try { await body(); } finally { delete global.window; }
}

const menuEvent = (shiftKey = false) => {
  const event = { clientX: 120, clientY: 48, shiftKey, prevented: false, preventDefault() { event.prevented = true; } };
  return event;
};

test("openMenu leaves the browser's menu outside HelloSeal", async () => {
  const event = menuEvent();
  assert.equal(await openMenu(event, [{ id: "a", label: "A" }]), null);
  assert.equal(event.prevented, false);
  await inFrame("", async () => {
    configure({ baseUrl: "https://seal.example/api", appId: "app-1", appKey: "key", fetch: (async () => { throw new Error("should not be called"); }) as typeof fetch });
    const exported = menuEvent();
    assert.equal(await openMenu(exported, [{ id: "a", label: "A" }]), null);
    assert.equal(exported.prevented, false);
  });
});

test("openMenu leaves the browser's menu when Shift is held", async () => {
  useTransport(fakeTransport(() => { throw new Error("should not be called"); }).transport);
  await inFrame("", async () => {
    const event = menuEvent(true);
    assert.equal(await openMenu(event, [{ id: "a", label: "A" }]), null);
    assert.equal(event.prevented, false);
  });
});

test("openMenu asks the host for its menu and resolves with the app item picked", async () => {
  const sent: unknown[] = [];
  let answer: unknown = { id: "applied" };
  useTransport(fakeTransport((method, params) => { sent.push([method, params]); return answer; }).transport);
  await inFrame("  Senior Backend Engineer\n ", async () => {
    const event = menuEvent();
    const items = [{ id: "applied", label: "Mark as applied" }, { id: "drop", label: "Remove", danger: true }];
    const choice = openMenu(event, items, { about: "  Senior Backend Engineer · Monzo " });
    assert.equal(event.prevented, true, "prevented before the host answers");
    assert.equal(await choice, "applied");
    assert.deepEqual(sent, [["menu.open", { x: 120, y: 48, items, about: "Senior Backend Engineer · Monzo", selection: "Senior Backend Engineer" }]]);
    answer = { id: null };
    assert.equal(await openMenu(menuEvent()), null);
    answer = { id: "not-offered" };
    assert.equal(await openMenu(menuEvent(), items), null);
  });
  useTransport(fakeTransport(() => { throw new OpenSealAppError("invalid_request", "Unknown request menu.open."); }).transport);
  await inFrame("", async () => assert.equal(await openMenu(menuEvent(), [{ id: "a", label: "A" }]), null));
});

test("openMenu refuses invalid items and keeps the browser's menu", async () => {
  useTransport(fakeTransport(() => { throw new Error("should not be called"); }).transport);
  await inFrame("", async () => {
    const invalid = (error: unknown) => error instanceof OpenSealAppError && error.code === "invalid_request";
    for (const items of [
      [{ id: "a", label: "A" }, { id: "a", label: "B" }],
      [{ id: "has space", label: "A" }],
      [{ id: "a", label: "x".repeat(61) }],
      [{ id: "a", label: "two\nlines" }],
      Array.from({ length: 13 }, (_, n) => ({ id: `i${n}`, label: "Item" })),
    ]) {
      const event = menuEvent();
      await assert.rejects(openMenu(event, items), invalid);
      assert.equal(event.prevented, false);
    }
  });
  assert.equal(menuRequestProblem({ x: 1, y: 2, items: [], about: "a".repeat(300), selection: "b".repeat(4000) }), undefined);
  assert.notEqual(menuRequestProblem({ x: Number.NaN, y: 2, items: [] }), undefined);
});

test("an exported app has no HelloSeal menu", async () => {
  const transport = httpTransport({ baseUrl: "https://seal.example/api", appId: "app-1", appKey: "key", fetch: (async () => { throw new Error("should not be called"); }) as typeof fetch });
  await assert.rejects(transport.request("menu.open", { x: 0, y: 0, items: [] }), (error: unknown) => error instanceof OpenSealAppError && error.code === "not_available");
});
