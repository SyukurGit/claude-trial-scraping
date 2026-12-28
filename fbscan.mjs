// Runs next to Chrome, on the server or a box:
// node fbscan.mjs MAX_AGE_SECONDS GROUP_ID... GROUP/POST_ID...
// Reads the newest posts of each Facebook group, and the newest comments on
// each given post, in a signed-in Chrome through its local DevTools port. Then
// prints gzip+base64 JSON.
import { gzipSync } from "node:zlib";

const [maxAge, ...targets] = process.argv.slice(2);
const groups = targets.filter((t) => !t.includes("/"));
const threads = targets.filter((t) => t.includes("/"));
const since = Date.now() / 1000 - Number(maxAge);
const referral = /^https:\/\/\S*claude\.ai\S*referral/i;
// Stay well inside the caller's timeout so a slow feed still returns the rest.
const deadline = Date.now() + 60000;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const version = await (await fetch("http://127.0.0.1:9222/json/version")).json();
const ws = new WebSocket(version.webSocketDebuggerUrl);
await new Promise((resolve, reject) => {
  ws.onopen = resolve;
  ws.onerror = () => reject(new Error("DevTools tidak terhubung"));
});
let seq = 0;
const pending = new Map();
const handlers = new Map();
ws.onmessage = (event) => {
  const m = JSON.parse(event.data);
  const call = pending.get(m.id);
  if (call) {
    pending.delete(m.id);
    m.error ? call.reject(new Error(m.error.message)) : call.resolve(m.result);
  } else if (m.sessionId) {
    handlers.get(m.sessionId)?.(m);
  }
};
const send = (method, params = {}, sessionId) =>
  new Promise((resolve, reject) => {
    const id = ++seq;
    pending.set(id, { resolve, reject });
    ws.send(JSON.stringify({ id, method, params, sessionId }));
  });

// Comments and reactions sit under feedback; only the post itself counts.
function story(node, group) {
  let at = typeof node.creation_time === "number" ? node.creation_time : 0;
  let url = "";
  const texts = [];
  const links = new Set();
  const visit = (o, key) => {
    if (typeof o === "string") {
      if (referral.test(o)) links.add(o);
      return;
    }
    if (!o || typeof o !== "object" || key === "feedback" || o.__typename === "Comment") return;
    if (Array.isArray(o)) {
      for (const v of o) visit(v, key);
      return;
    }
    if (!at && typeof o.creation_time === "number") at = o.creation_time;
    if (typeof o.message?.text === "string" && !texts.includes(o.message.text)) texts.push(o.message.text);
    if (!url && /^https:\/\/www\.facebook\.com\/groups\/[^/]+\/(posts|permalink)\/\d+\//.test(o.url)) url = o.url.split("?")[0];
    for (const [k, v] of Object.entries(o)) visit(v, k);
  };
  visit(node, "");
  url ||= `https://www.facebook.com/groups/${group}/posts/${node.post_id}/`;
  return { url, at, text: texts.join("\n").slice(0, 3000), links: [...links].slice(0, 20) };
}

function stories(o, add) {
  if (!o || typeof o !== "object") return;
  if (o.__typename === "Story" && typeof o.post_id === "string") return add(o);
  for (const v of Array.isArray(o) ? o : Object.values(o)) stories(v, add);
}

// Replies sit under feedback, and a reply can nest the comment it answers:
// neither one's links belong to this comment or share its time.
function comment(node, thread) {
  const links = new Set();
  const visit = (o, key) => {
    if (typeof o === "string") {
      if (referral.test(o)) links.add(o);
      return;
    }
    if (!o || typeof o !== "object" || key === "feedback" || (o !== node && o.__typename === "Comment")) return;
    for (const [k, v] of Object.entries(o)) visit(v, k);
  };
  visit(node, "");
  const url = `https://www.facebook.com/groups/${thread.replace("/", "/posts/")}/?comment_id=${node.legacy_fbid}`;
  return { url, at: node.created_time, text: (node.body?.text ?? "").slice(0, 3000), links: [...links].slice(0, 20) };
}

function comments(o, add) {
  if (!o || typeof o !== "object") return;
  if (o.__typename === "Comment" && o.legacy_fbid && typeof o.created_time === "number") add(o);
  for (const v of Array.isArray(o) ? o : Object.values(o)) comments(v, add);
}

const pageData = (html) => [...html.matchAll(/<script type="application\/json"[^>]*>(.*?)<\/script>/gs)].map((m) => m[1]);
const decode = (b) => (b.base64Encoded ? Buffer.from(b.body, "base64").toString() : b.body);

// The post's own document carries its comments, so there is no need to wait
// for the page to render.
async function scanThread(thread) {
  const { targetId } = await send("Target.createTarget", { url: "about:blank", newWindow: true });
  try {
    const { sessionId } = await send("Target.attachToTarget", { targetId, flatten: true });
    const loaded = new Promise((resolve) => {
      let id;
      handlers.set(sessionId, ({ method, params: p }) => {
        if (method === "Network.requestWillBeSent" && p.type === "Document" && p.frameId === targetId) id = p.requestId;
        if (method === "Network.loadingFinished" && p.requestId === id) resolve(id);
      });
    });
    await send("Network.enable", {}, sessionId);
    await send("Page.navigate", { url: `https://www.facebook.com/groups/${thread.replace("/", "/posts/")}/` }, sessionId);
    const requestId = await Promise.race([loaded, sleep(10000)]);
    const found = new Map();
    for (const blob of pageData(decode(await send("Network.getResponseBody", { requestId }, sessionId)))) {
      try {
        comments(JSON.parse(blob), (node) => found.set(node.legacy_fbid, comment(node, thread)));
      } catch {}
    }
    return [...found.values()].filter((c) => c.at >= since);
  } catch {
    return []; // Deleted or slow posts are tried again on the next scan.
  } finally {
    await send("Target.closeTarget", { targetId }).catch(() => {});
  }
}

// The page carries the first post; the feed query streams three more per
// page, only while the window renders, so a background tab never pages and
// parallel windows paged unreliably. Scan one group at a time and page until
// a whole page is older than the window: pinned posts can be old.
async function scan(group) {
  const { targetId } = await send("Target.createTarget", { url: "about:blank", newWindow: true });
  try {
    const { sessionId } = await send("Target.attachToTarget", { targetId, flatten: true });
    const found = new Map();
    const open = new Map();
    const reads = [];
    let loaded = false;
    let pages = 0;
    let recent = 0;
    const read = (body, page) => {
      const blobs = page ? body.replace(/^for \(;;\);/, "").split("\n") : pageData(body);
      for (const blob of blobs) {
        try {
          stories(JSON.parse(blob), (node) => {
            if (found.has(node.post_id)) return;
            const s = story(node, group);
            found.set(node.post_id, s);
            if (page && s.at >= since) recent++;
          });
        } catch {}
      }
    };
    handlers.set(sessionId, ({ method, params: p }) => {
      if (method === "Page.loadEventFired") loaded = true;
      if (method === "Network.requestWillBeSent") {
        const page = /StoriesPagination/.test(p.request.postData || "");
        if (page && !open.has(p.requestId)) pages++;
        // Subframe documents can stay open for seconds; only the page itself counts.
        if (page || (p.type === "Document" && p.frameId === targetId)) open.set(p.requestId, page);
      }
      if ((method === "Network.loadingFinished" || method === "Network.loadingFailed") && open.has(p.requestId)) {
        const page = open.get(p.requestId);
        reads.push(
          (method === "Network.loadingFinished" ? send("Network.getResponseBody", { requestId: p.requestId }, sessionId) : Promise.reject())
            .then((b) => read(decode(b), page), () => {})
            .finally(() => open.delete(p.requestId)),
        );
      }
    });
    await send("Network.enable", {}, sessionId);
    await send("Page.enable", {}, sessionId);
    await send("Page.navigate", { url: `https://www.facebook.com/groups/${group}/?sorting_setting=CHRONOLOGICAL` }, sessionId);
    for (let i = 0; i < 80 && !loaded; i++) await sleep(250);
    const path = (await send("Runtime.evaluate", { expression: "location.pathname", returnByValue: true }, sessionId)).result.value;
    if (/^\/(login|checkpoint)/.test(path)) return { group, wall: path.split("/")[1] };
    // The feed attaches its scroll handler a few seconds after load and only
    // reacts to movement, so bounce a screen up and back down until it pages.
    const more = async () => {
      const paged = pages;
      for (let i = 0, wait = Date.now() + 6000; Date.now() < wait && pages === paged; i++) {
        const y = `document.documentElement.scrollHeight - ${i % 2 ? 2 : 1} * innerHeight`;
        await send("Runtime.evaluate", { expression: `scrollTo(0, ${y})` }, sessionId);
        await sleep(500);
      }
      return pages > paged;
    };
    for (let seen = 0, end = Math.min(Date.now() + 15000, deadline); ; ) {
      for (const wait = Date.now() + 8000; Date.now() < wait && open.size > 0; ) await sleep(250);
      await Promise.all(reads);
      if ((pages > 0 && recent === seen) || Date.now() > end) break;
      seen = recent;
      if (!(await more())) break;
    }
    return { group, pages, stories: found.size, posts: [...found.values()].filter((s) => s.at >= since) };
  } catch {
    return { group, failed: true };
  } finally {
    await send("Target.closeTarget", { targetId }).catch(() => {});
  }
}

const { cookies } = await send("Storage.getCookies");
const signedIn = cookies.some((c) => c.name === "c_user" && c.domain.endsWith("facebook.com"));
const results = [];
for (const group of signedIn ? groups : []) {
  results.push(Date.now() < deadline ? await scan(group) : { group, failed: true });
  // Every other group would hit the same login wall.
  if (results.at(-1).wall) break;
}
const wall = signedIn ? results.find((r) => r.wall)?.wall : "login";
const answers = [];
for (const thread of signedIn && !wall ? threads : []) {
  if (Date.now() < deadline) answers.push(...(await scanThread(thread)));
}
ws.close();
process.stdout.write(gzipSync(JSON.stringify({ wall: wall || "", groups: results, comments: answers })).toString("base64"));
