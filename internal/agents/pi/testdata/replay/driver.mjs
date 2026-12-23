import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { pathToFileURL } from "node:url"

const opts = JSON.parse(process.argv[2])
const lines = readFileSync(opts.recording, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l))
mkdirSync(opts.out, { recursive: true })

const proc = lines.find((l) => l.e === "_process") ?? {}
if (proc.platform) Object.defineProperty(process, "platform", { value: proc.platform })
const extDir = dirname(opts.ext)
function fakeModule(name, source) {
  const dir = join(extDir, "node_modules", ...name.split("/"))
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, "package.json"), JSON.stringify({ name, type: "module", main: "index.js" }))
  writeFileSync(join(dir, "index.js"), source)
}
if (opts.host) {
  const exports = { ...opts.host }
  if (exports.VERSION === null || exports.VERSION === undefined) exports.VERSION = proc.version
  let src = ""
  for (const [k, v] of Object.entries(exports)) if (v !== undefined && v !== null) src += `export const ${k} = ${JSON.stringify(v)}\n`
  fakeModule("@earendil-works/pi-coding-agent", src)
}
for (const m of opts.modules ?? []) fakeModule(m, "export const present = true\n")

let now = lines.find((l) => typeof l.t === "number")?.t ?? 0
Date.now = () => now

const posts = []
let failLeft = opts.failPosts ?? 0
let unauthorizedLeft = opts.unauthorized ?? 0
globalThis.fetch = async (url, init) => {
  const u = new URL(String(url))
  const authorization = String(init?.headers?.Authorization ?? init?.headers?.authorization ?? "")
  const status = unauthorizedLeft > 0 ? 401 : failLeft > 0 ? 503 : 200
  posts.push({ path: u.pathname, body: String(init?.body ?? ""), status, authorization })
  if (opts.slowToken && authorization === "Bearer " + opts.slowToken) await new Promise((r) => setTimeout(r, opts.slowMs ?? 0))
  if (unauthorizedLeft > 0) {
    unauthorizedLeft--
    return new Response("", { status: 401 })
  }
  if (failLeft > 0) {
    failLeft--
    return new Response("", { status: 503 })
  }
  return new Response("", { status: 200 })
}

const sessions = new Map()
let standIns = 0
function session(id) {
  let s = sessions.get(id)
  if (!s) {
    s = { id, entries: [], byId: new Map(), header: null, file: undefined }
    sessions.set(id, s)
  }
  return s
}

function manager(s, leaf) {
  return {
    getSessionId: () => s.id,
    getSessionFile: () => s.file,
    getHeader: () => (s.header ? { ...s.header } : null),
    getEntries: () => s.entries.slice(),
    getEntry: (id) => s.byId.get(id),
    getLeafId: () => leaf ?? null,
    getLeafEntry: () => (leaf ? s.byId.get(leaf) : undefined),
    getBranch: (from) => {
      const out = []
      for (let cur = from ?? leaf; cur; ) {
        const e = s.byId.get(cur)
        if (!e) break
        out.unshift(e)
        cur = e.parentId
      }
      return out
    },
    getSessionName: () => {
      for (let i = s.entries.length - 1; i >= 0; i--) if (s.entries[i].type === "session_info") return s.entries[i].name || undefined
      return undefined
    },
  }
}

function context(c) {
  const s = session(c.sessionId)
  const model = c.modelProvider || c.modelId ? { provider: c.modelProvider, id: c.modelId } : undefined
  return {
    cwd: c.cwd,
    mode: c.mode,
    hasUI: c.mode === "tui" || c.mode === "rpc",
    model,
    sessionManager: manager(s, c.leafId),
    modelRegistry: { isUsingOAuth: (m) => (m === model ? c.oauth : false) },
    isIdle: () => true,
    signal: undefined,
  }
}

const extURL = pathToFileURL(opts.ext).href
const reloadURL = opts.reloadExt ? pathToFileURL(opts.reloadExt).href : extURL
const shutdownMs = []
let mod = null
let imports = 0
let factoryRuns = 0
let registered = 0
const tables = new Map()
const errors = []
const settled = []
const injected = []
const rewritten = new Map()

function hooksLogged() {
  const log = process.env.TERMA_TEST_HOOK_LOG
  if (!log || !existsSync(log)) return []
  return readFileSync(log, "utf8").split("\n").filter(Boolean).map((l) => l.split("\t")[0])
}

async function load(fresh) {
  if (!mod || fresh) mod = await import((fresh ? reloadURL : extURL) + (imports++ > 0 ? "?reload=" + imports : ""))
}

async function runFactory(sessionId) {
  const table = new Map()
  const api = {
    on: (name, fn) => {
      registered++
      if (!table.has(name)) table.set(name, [])
      table.get(name).push(fn)
    },
  }
  factoryRuns++
  await mod.default(api)
  tables.set(sessionId, table)
  return table
}

for (const l of lines) {
  if (l.e === "_process") continue
  if (l.e === "_session") {
    const s = session(l.sessionId)
    s.entries = []
    s.byId = new Map()
    s.file = l.sessionFile || undefined
    s.header = l.header ? { ...l.header } : null
    if (s.header && s.header.parentSession && l.parentHeaderId) {
      const p = join(opts.out, "parent-" + ++standIns + ".jsonl")
      if (!l.parentMissing) {
        let source = l.parentEntries
        if (!Array.isArray(source)) {
          const held = [...sessions.values()].find((o) => o !== s && o.file && o.file === s.header.parentSession)
          source = held ? held.entries : []
        }
        const header = { type: "session", version: 3, id: l.parentHeaderId, cwd: l.parentHeaderCwd }
        writeFileSync(p, [header, ...source].map((e) => JSON.stringify(e) + "\n").join(""))
      }
      s.header.parentSession = p
    }
    continue
  }
  if (l.e === "_entries") {
    const s = session(l.sessionId)
    for (const e of l.entries) {
      if (s.byId.has(e.id)) continue
      s.entries.push(e)
      s.byId.set(e.id, e)
    }
    continue
  }
  if (l.e === "_idle") {
    const state = globalThis[Symbol.for("terma.pi.state/1")]
    while (state && state.hooks.pending > 0) await new Promise((r) => setTimeout(r, 10))
    continue
  }
  if (typeof l.t === "number") now = l.t
  const ctx = context(l.ctx)
  const id = l.ctx.sessionId
  let table = tables.get(id)
  if (l.e === "session_start") {
    const reload = l.event?.reason === "reload"
    await load(reload)
    table = await runFactory(id)
  } else if (!table) {
    await load(false)
    table = await runFactory(id)
  }
  if (l.e === "tool_execution_end" && rewritten.has(l.event?.toolCallId)) {
    l.event.result = { ...l.event.result, content: rewritten.get(l.event.toolCallId) }
  }
  for (const fn of table.get(l.e) ?? []) {
    try {
      const began = performance.now()
      const p = fn(l.event, ctx)
      const r = await p
      if (l.e === "session_shutdown") shutdownMs.push(performance.now() - began)
      if (l.e === "tool_result" && opts.coachReply && Array.isArray(r?.content)) rewritten.set(l.event.toolCallId, r.content)
      else if (l.e === "before_agent_start" && opts.coachReply && r?.message) injected.push(r.message)
      else if (r !== undefined) errors.push(`${l.e} returned ${JSON.stringify(r)}`)
      if (opts.trace) settled.push({ e: l.e, tool: l.event?.toolName ?? "", promise: !!p && typeof p.then === "function", hooks: hooksLogged() })
    } catch (err) {
      errors.push(`${l.e} threw ${err?.stack ?? err}`)
    }
  }
}

const state = globalThis[Symbol.for("terma.pi.state/1")]
function idle() {
  if (!state) return true
  const ex = state.exporter
  return ex.spans.length === 0 && ex.records.length === 0 && ex.batches.length === 0 && !ex.draining && state.hooks.pending === 0
}
let prevDrained = true
const hadPrev = !!state?.exporter?.prevInflight
if (hadPrev) {
  prevDrained = false
  await Promise.race([
    Promise.all([state.exporter.inflight, state.exporter.prevInflight]).then(() => {
      prevDrained = true
    }),
    new Promise((r) => setTimeout(r, 30000)),
  ])
}
const start = performance.now()
let quiet = 0
while (performance.now() - start < 30000) {
  if (idle()) {
    if (++quiet >= 3) break
  } else quiet = 0
  await new Promise((r) => setTimeout(r, 50))
}

writeFileSync(
  join(opts.out, "result.json"),
  JSON.stringify({
    pid: process.pid,
    registered,
    factoryRuns,
    imports,
    idle: idle(),
    errors,
    settled,
    envParent: process.env.TERMA_PI_PARENT ?? null,
    posts,
    shutdownMs,
    prevDrained,
    hadPrev,
    exporterVersion: state?.exporter?.version ?? null,
    dropped: state?.exporter?.dropped ?? 0,
    injected,
    rewritten: Object.fromEntries(rewritten),
  }),
)
process.exit(0)
