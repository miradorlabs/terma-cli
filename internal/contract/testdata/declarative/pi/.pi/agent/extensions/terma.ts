// Terma extension for Pi (@earendil-works/pi-coding-agent).

const CONFIG: TermaConfig | null = {"version":2,"endpoint":"http://127.0.0.1:43180","authCommand":["/usr/local/bin/terma","relay","auth-header","--json"],"includePrompts":true,"includeToolContent":true,"hookCommand":["/usr/local/bin/terma","hook"]} /* terma:config */

import { createHash } from "node:crypto"
import { execFileSync, spawn } from "node:child_process"
import { closeSync, openSync, readFileSync, readSync } from "node:fs"
import { homedir } from "node:os"
import { join, resolve } from "node:path"
import { fileURLToPath } from "node:url"

type TermaConfig = {
  version: 1 | 2
  endpoint: string
  headers?: Record<string, string>
  authCommand?: string[]
  includePrompts: boolean
  includeToolContent: boolean
  hookCommand: string[]
}

const MIN_PI = "1.5.0"

const MAX_TEXT = 64 * 1024
const MAX_TOOL_CONTENT = 16 * 1024
const MAX_ERROR = 1024
const BATCH_SIZE = 64
const BATCH_DELAY_MS = 1000
const MAX_RETRIES = 5
const MAX_PENDING_BATCHES = 32
const MAX_PENDING_BYTES = 8 * 1024 * 1024
const POST_TIMEOUT_MS = 10000
const HOOK_TIMEOUT_MS = 2000
const HOOK_KILL_GRACE_MS = 250
const MAX_HOOK_QUEUE = 64
const EXIT_MS = 4000
const MAX_SESSIONS = 256
const MAX_TOOLS = 1024
const MAX_HELD = 1024
const MAX_WALK = 100000
const MAX_ISSUER_WALK = 256
const MAX_ANCESTORS = 32
const PS_TIMEOUT_MS = 1000
const MAX_MCP_NAME = 256
const MAX_HEADER = 16 * 1024
const AUTH_TTL_MS = 5 * 60 * 1000
const AUTH_EMPTY_TTL_MS = 30 * 1000
const AUTH_TIMEOUT_MS = 1000
const AUTH_ERROR_RETRIES = 1
const AUTH_RETRY_BACKOFF_MS = 150
const EXPORTER_VERSION = 2

const AGENT = "pi"
const SCOPE = { name: "terma-pi", version: "2" }
const SPAN_KIND_INTERNAL = 1
const SPAN_KIND_CLIENT = 3
const FILE_TOOLS = new Set(["read", "write", "edit"])
const EDIT_TOOLS = new Set(["write", "edit"])
const MCP_RESOURCE_TOOLS = new Set(["list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"])
const UNICODE_SPACES = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]/g

type Tool = {
  name: string
  args: unknown
  start: number
  entry: string
  files: string[] | null
}

type Held = {
  toolCallId: string
  entry: string
  name: string
  start: number
  end: number
  attrs: Record<string, unknown>
  error: boolean
}

type Session = {
  id: string
  read: number
  mode: string
  forkedFrom: string
  parent: string
  tools: Map<string, Tool>
  held: Held[]
  compact: { reason: string; at: number } | null
}

type Batch = { cfg: TermaConfig; sends: [string, string][]; items: number; bytes: number }

type Auth = { kind: "ok"; headers: Record<string, string> } | { kind: "empty" } | { kind: "error" }

type AuthState = {
  headers: Record<string, string>
  at: number | null
  emptyAt: number | null
  key: string
  pending: Promise<Auth> | null
  pendingKey: string
}

type Exporter = {
  version: number
  spans: unknown[]
  records: unknown[]
  timer: any
  batches: Batch[]
  pendingBytes: number
  draining: boolean
  inflight: Promise<void>
  prevInflight?: Promise<void>
  dropped: number
  auth: AuthState
}

type State = {
  config: TermaConfig | null
  version: string
  exporter: Exporter
  hooks: { queue: Promise<void>; pending: number }
  inherited: string
  link: string | null
  sessions: Map<string, Session>
}

const KEY = Symbol.for("terma.pi.state/1")
const st: State = ((globalThis as any)[KEY] ??= newState())
if (st.exporter.version !== EXPORTER_VERSION) {
  const prev = st.exporter
  if (prev.timer) {
    clearTimeout(prev.timer)
    prev.timer = null
  }
  const next = newExporter(prev.draining ? prev.inflight : undefined)
  next.spans = prev.spans
  next.records = prev.records
  prev.spans = []
  prev.records = []
  st.exporter = next
  if (next.spans.length + next.records.length > 0) {
    next.timer = setTimeout(() => void flush(), BATCH_DELAY_MS)
    next.timer?.unref?.()
  }
}

function newExporter(prevInflight?: Promise<void>): Exporter {
  return {
    version: EXPORTER_VERSION,
    spans: [],
    records: [],
    timer: null,
    batches: [],
    pendingBytes: 0,
    draining: false,
    inflight: Promise.resolve(),
    prevInflight,
    dropped: 0,
    auth: { headers: {}, at: null, emptyAt: null, key: "", pending: null, pendingKey: "" },
  }
}

function newState(): State {
  let inherited = ""
  try {
    inherited = typeof process.env.TERMA_PI_PARENT === "string" ? process.env.TERMA_PI_PARENT : ""
  } catch {}
  return {
    config: null,
    version: "",
    exporter: newExporter(),
    hooks: { queue: Promise.resolve(), pending: 0 },
    inherited,
    link: null,
    sessions: new Map(),
  }
}

function remember<V>(coll: Map<string, V>, key: string, value: V, max: number) {
  coll.delete(key)
  coll.set(key, value)
  while (coll.size > max) coll.delete(coll.keys().next().value as string)
}

function within<T>(p: Promise<T>, ms: number, fallback: T, hold = false): Promise<T> {
  let t: any
  return Promise.race([
    p,
    new Promise<T>((r) => {
      t = setTimeout(() => r(fallback), ms)
      if (!hold) t?.unref?.()
    }),
  ]).finally(() => clearTimeout(t))
}

function sleep(ms: number): Promise<void> {
  return new Promise((r) => {
    const t: any = setTimeout(r, ms)
    t?.unref?.()
  })
}

function str(v: unknown): string {
  return typeof v === "string" ? v : ""
}

function num(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined
}

function cut(s: string, max: number): string {
  return s.length > max ? s.slice(0, max) : s
}

function textOf(content: unknown): string {
  if (typeof content === "string") return content
  if (!Array.isArray(content)) return ""
  return content
    .filter((p: any) => p && p.type === "text" && typeof p.text === "string")
    .map((p: any) => p.text)
    .join("\n")
}

function timeOf(e: any): number {
  const t = typeof e?.timestamp === "string" ? Date.parse(e.timestamp) : num(e?.timestamp)
  return t !== undefined && Number.isFinite(t) ? t : Date.now()
}

function atLeast(version: string, min: string): boolean {
  const parse = (v: string) => {
    const m = /^(\d+)\.(\d+)\.(\d+)/.exec(v)
    return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : null
  }
  const a = parse(version)
  const b = parse(min)
  if (!a || !b) return false
  for (let i = 0; i < 3; i++) if (a[i] !== b[i]) return a[i] > b[i]
  return true
}

function sha(s: string): string {
  return createHash("sha256").update(s).digest("hex")
}

function traceId(session: string): string {
  return sha(AGENT + ":" + session).slice(0, 32)
}

function callSpanId(session: string, callId: string): string {
  return sha("terma-pi-span:call:" + session + ":" + callId).slice(0, 16)
}

function toolSpanId(toolCallId: string): string {
  return sha("terma-pi-span:tool:" + toolCallId).slice(0, 16)
}

function qualify(session: string, callId: string, toolCallId: string): string {
  return session + ":" + callId + ":" + toolCallId
}

function nanos(ms: number): string {
  return (BigInt(Math.round(ms)) * 1000000n).toString()
}

type Double = { __double: number }

function double(n: number): Double {
  return { __double: n }
}

type AnyValue = {
  stringValue?: string
  intValue?: string
  doubleValue?: number
  boolValue?: boolean
  arrayValue?: { values: { stringValue: string }[] }
}

function attr(key: string, v: unknown): { key: string; value: AnyValue } | null {
  if (v === undefined || v === null || v === "") return null
  switch (typeof v) {
    case "string":
      return { key, value: { stringValue: v } }
    case "boolean":
      return { key, value: { boolValue: v } }
    case "number":
      if (!Number.isFinite(v)) return null
      return Number.isInteger(v) ? { key, value: { intValue: String(v) } } : { key, value: { doubleValue: v } }
    case "object": {
      if (Array.isArray(v)) {
        const values = v.filter((x) => typeof x === "string").map((x) => ({ stringValue: x as string }))
        return values.length > 0 ? { key, value: { arrayValue: { values } } } : null
      }
      const d = (v as Double).__double
      return typeof d === "number" && Number.isFinite(d) ? { key, value: { doubleValue: d } } : null
    }
    default:
      return null
  }
}

function attrs(m: Record<string, unknown>) {
  const out: { key: string; value: AnyValue }[] = []
  for (const [k, v] of Object.entries(m)) {
    const a = attr(k, v)
    if (a) out.push(a)
  }
  return out
}

function exportItem(kind: "spans" | "records", item: unknown) {
  const ex = st.exporter
  ex[kind].push(item)
  if (ex.spans.length + ex.records.length >= BATCH_SIZE) {
    void flush()
    return
  }
  if (ex.timer) return
  ex.timer = setTimeout(() => void flush(), BATCH_DELAY_MS)
  ex.timer?.unref?.()
}

function flush(): Promise<void> {
  const ex = st.exporter
  if (ex.timer) {
    clearTimeout(ex.timer)
    ex.timer = null
  }
  const spans = ex.spans
  const records = ex.records
  ex.spans = []
  ex.records = []
  const cfg = st.config
  if ((spans.length === 0 && records.length === 0) || !cfg) return allInflight(ex)
  const resource = { attributes: attrs({ "service.name": AGENT, "telemetry.sdk.name": "terma-" + AGENT }) }
  const sends: [string, string][] = []
  if (spans.length > 0) sends.push(["/v1/traces", JSON.stringify({ resourceSpans: [{ resource, scopeSpans: [{ scope: SCOPE, spans }] }] })])
  if (records.length > 0) sends.push(["/v1/logs", JSON.stringify({ resourceLogs: [{ resource, scopeLogs: [{ scope: SCOPE, logRecords: records }] }] })])
  const bytes = sends.reduce((n, [, payload]) => n + Buffer.byteLength(payload), 0)
  ex.batches.push({ cfg, sends, items: spans.length + records.length, bytes })
  ex.pendingBytes += bytes
  while (ex.batches.length > MAX_PENDING_BATCHES || (ex.pendingBytes > MAX_PENDING_BYTES && ex.batches.length > 1)) {
    const old = ex.batches.shift()!
    ex.pendingBytes -= old.bytes
    ex.dropped += old.items
  }
  if (!ex.draining) {
    ex.draining = true
    ex.inflight = drain()
  }
  return allInflight(ex)
}

function allInflight(ex: Exporter): Promise<void> {
  if (!ex.prevInflight) return ex.inflight
  return Promise.all([ex.inflight, ex.prevInflight]).then(() => undefined)
}

async function drain() {
  const ex = st.exporter
  try {
    while (ex.batches.length > 0) {
      const { cfg, sends, items, bytes } = ex.batches.shift()!
      ex.pendingBytes -= bytes
      const auth = await authFor(ex, cfg)
      if (auth.kind !== "ok") {
        ex.dropped += items
        continue
      }
      for (const [path, payload] of sends) {
        let sent: Sent = "failed"
        try {
          sent = await post(cfg, path, payload, auth.headers)
        } catch {}
        if (sent === "unauthorized") {
          clearAuth(ex)
          break
        }
      }
    }
  } finally {
    ex.draining = false
  }
}

type Sent = "ok" | "unauthorized" | "failed"

async function post(cfg: TermaConfig, path: string, payload: string, headers: Record<string, string>): Promise<Sent> {
  if (!cfg.endpoint) return "failed"
  for (let attempt = 0; attempt <= MAX_RETRIES; attempt++) {
    try {
      const res = await fetch(cfg.endpoint.replace(/\/+$/, "") + path, {
        method: "POST",
        headers: { "content-type": "application/json", ...headers },
        body: payload,
        signal: AbortSignal.timeout(POST_TIMEOUT_MS),
      })
      await res.arrayBuffer().catch(() => {})
      if (res.ok) return "ok"
      if (res.status === 401 || res.status === 403) return "unauthorized"
      if (res.status < 500 && res.status !== 429) return "failed"
    } catch {
    }
    if (attempt < MAX_RETRIES) await sleep(Math.min(30000, 1000 * 2 ** attempt))
  }
  return "failed"
}

function clearAuth(ex: Exporter) {
  ex.auth.headers = {}
  ex.auth.at = null
  ex.auth.emptyAt = null
}

function fresh(at: number | null, now: number, ttl: number): boolean {
  return at !== null && now >= at && now - at < ttl
}

function authCommandOf(cfg: TermaConfig): string[] | null {
  const cmd = cfg.authCommand
  if (!Array.isArray(cmd) || cmd.length === 0 || !cmd.every((a) => typeof a === "string") || cmd[0] === "") return null
  return cmd
}

async function authFor(ex: Exporter, cfg: TermaConfig): Promise<Auth> {
  for (let attempt = 0; ; attempt++) {
    const auth = await resolveAuth(ex, cfg)
    if (auth.kind !== "error" || attempt >= AUTH_ERROR_RETRIES) return auth
    await sleep(AUTH_RETRY_BACKOFF_MS)
  }
}

function resolveAuth(ex: Exporter, cfg: TermaConfig): Promise<Auth> {
  if (cfg.version !== 2) return Promise.resolve({ kind: "ok", headers: cfg.headers ?? {} })
  const cmd = authCommandOf(cfg)
  if (!cmd) return Promise.resolve({ kind: "empty" })
  const a = ex.auth
  const key = JSON.stringify(cmd)
  if (a.key !== key) {
    clearAuth(ex)
    a.key = key
  }
  const now = Date.now()
  if (fresh(a.at, now, AUTH_TTL_MS)) return Promise.resolve({ kind: "ok", headers: a.headers })
  if (fresh(a.emptyAt, now, AUTH_EMPTY_TTL_MS)) return Promise.resolve({ kind: "empty" })
  if (!a.pending || a.pendingKey !== key) {
    const pending: Promise<Auth> = runAuth(cmd)
      .then((auth) => {
        if (a.key === key) {
          if (auth.kind === "ok") {
            a.headers = auth.headers
            a.at = Date.now()
            a.emptyAt = null
          } else if (auth.kind === "empty") {
            a.headers = {}
            a.at = null
            a.emptyAt = Date.now()
          }
        }
        return auth
      })
      .finally(() => {
        if (a.pending === pending) a.pending = null
      })
    a.pending = pending
    a.pendingKey = key
  }
  return a.pending
}

function warmAuth() {
  const cfg = st.config
  if (cfg && cfg.version === 2) void resolveAuth(st.exporter, cfg).catch(() => undefined)
}

function runAuth(cmd: string[]): Promise<Auth> {
  return new Promise<Auth>((done) => {
    let settled = false
    let child: ReturnType<typeof spawn> | null = null
    let killTimer: any
    const chunks: Buffer[] = []
    let size = 0
    const finish = (auth: Auth) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      clearTimeout(killTimer)
      done(auth)
    }
    let stopping = false
    const stop = () => {
      if (stopping) return
      stopping = true
      try {
        child?.kill("SIGTERM")
      } catch {}
      killTimer = setTimeout(() => {
        try {
          child?.kill("SIGKILL")
        } catch {}
        child?.unref?.()
        finish({ kind: "error" })
      }, HOOK_KILL_GRACE_MS)
      killTimer?.unref?.()
    }
    const timer: any = setTimeout(() => {
      if (!child) return finish({ kind: "error" })
      stop()
    }, AUTH_TIMEOUT_MS)
    timer?.unref?.()
    try {
      const [bin, ...args] = cmd
      child = spawn(bin, args, { stdio: ["ignore", "pipe", "ignore"], windowsHide: true })
      child.on("error", () => finish({ kind: "error" }))
      child.stdout?.on("error", () => {})
      child.stdout?.on("data", (chunk: Buffer) => {
        size += chunk.length
        if (size > MAX_HEADER) {
          stop()
          return
        }
        chunks.push(chunk)
      })
      child.on("close", (code: number | null) => {
        if (size > MAX_HEADER || code !== 0) return finish({ kind: "error" })
        finish(parseAuth(Buffer.concat(chunks).toString("utf8")))
      })
    } catch {
      finish({ kind: "error" })
    }
  })
}

function parseAuth(text: string): Auth {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    return { kind: "error" }
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed) || Object.getPrototypeOf(parsed) !== Object.prototype) return { kind: "error" }
  const entries = Object.entries(parsed as Record<string, unknown>)
  if (entries.length === 0) return { kind: "empty" }
  const headers: Record<string, string> = {}
  let authorized = false
  for (const [k, v] of entries) {
    if (typeof v !== "string") return { kind: "error" }
    headers[k] = v
    if (k.toLowerCase() === "authorization" && v !== "") authorized = true
  }
  return authorized ? { kind: "ok", headers } : { kind: "error" }
}

function common(s: Session): Record<string, unknown> {
  return {
    "session.id": s.id,
    "pi.version": st.version,
    "pi.mode": s.mode,
    "pi.parent_session.id": s.parent,
    "pi.session.forked_from.id": s.forkedFrom,
  }
}

function emitSpan(s: Session, spanId: string, name: string, kind: number, start: number, end: number, a: Record<string, unknown>, error: boolean) {
  exportItem("spans", {
    traceId: traceId(s.id),
    spanId,
    name,
    kind,
    startTimeUnixNano: nanos(start),
    endTimeUnixNano: nanos(Math.max(start, end)),
    attributes: attrs({ ...common(s), ...a }),
    status: error ? { code: 2 } : {},
  })
}

function emitRecord(s: Session, event: string, body: string, a: Record<string, unknown>, time: number) {
  const t = nanos(time)
  exportItem("records", {
    timeUnixNano: t,
    observedTimeUnixNano: t,
    severityNumber: 9,
    severityText: "INFO",
    body: { stringValue: body },
    attributes: attrs({ "event.name": event, ...common(s), ...a }),
    traceId: traceId(s.id),
  })
}

function spawnHook(cfg: TermaConfig, event: string, payload: Record<string, unknown>): { result: Promise<boolean>; exit: Promise<void> } {
  let resolveExit!: () => void
  const exit = new Promise<void>((r) => {
    resolveExit = r
  })
  const result = new Promise<boolean>((done) => {
    let settled = false
    let exited = false
    let child: ReturnType<typeof spawn> | null = null
    let killTimer: any
    const finish = (ok: boolean) => {
      if (!settled) {
        settled = true
        clearTimeout(timer)
        clearTimeout(killTimer)
        done(ok)
      }
    }
    const markExited = () => {
      if (!exited) {
        exited = true
        clearTimeout(timer)
        clearTimeout(killTimer)
        resolveExit()
      }
    }
    const sendKill = (sig: NodeJS.Signals) => {
      try {
        child?.kill(sig)
      } catch (err: any) {
        if (err?.code === "ESRCH") markExited()
      }
    }
    const timer: any = setTimeout(() => {
      if (!child) {
        markExited()
        return finish(false)
      }
      sendKill("SIGTERM")
      killTimer = setTimeout(() => {
        sendKill("SIGKILL")
        child?.unref?.()
        finish(false)
      }, HOOK_KILL_GRACE_MS)
      killTimer?.unref?.()
    }, HOOK_TIMEOUT_MS)
    timer?.unref?.()
    try {
      const [cmd, ...args] = cfg.hookCommand
      child = spawn(cmd, [...args, event], { stdio: ["pipe", "ignore", "ignore"], detached: false })
      child.on("error", (err: any) => {
        if (!child?.pid || err?.code === "ESRCH") markExited()
        finish(false)
      })
      child.on("close", (code: number | null) => {
        markExited()
        finish(code === 0)
      })
      child.stdin?.on("error", () => {})
      child.stdin?.end(JSON.stringify(payload))
    } catch {
      markExited()
      finish(false)
    }
  })
  return { result, exit }
}

function queuedHook(event: string, payload: Record<string, unknown>): Promise<boolean> {
  const cfg = st.config
  const h = st.hooks
  if (!cfg || h.pending >= MAX_HOOK_QUEUE) return Promise.resolve(false)
  h.pending++
  const slot = h.queue.then(() => spawnHook(cfg, AGENT + "-" + event, payload))
  h.queue = slot
    .then(
      (s) => s.exit,
      () => undefined,
    )
    .finally(() => {
      h.pending--
    })
  return within(
    slot.then(
      (s) => s.result,
      () => false,
    ),
    HOOK_TIMEOUT_MS + HOOK_KILL_GRACE_MS + 500,
    false,
  )
}

function normalized(p: string, piTool: boolean): string {
  let s = piTool ? p.replace(UNICODE_SPACES, " ") : p
  if (piTool && s.startsWith("@")) s = s.slice(1)
  if (s === "~") return homedir()
  if (s.startsWith("~/")) return join(homedir(), s.slice(2))
  if (/^file:\/\//.test(s)) return fileURLToPath(s)
  return s
}

function where(p: string, cwd: string): string {
  return resolve(normalized(cwd, false), normalized(p, true))
}

function filesOf(tool: string, args: any, cwd: string): string[] | null {
  const path = args?.path
  if (!FILE_TOOLS.has(tool) || typeof path !== "string" || !path) return null
  try {
    return [where(path, cwd)]
  } catch {
    return null
  }
}

function sessionIdOf(ctx: any): string {
  try {
    const id = ctx?.sessionManager?.getSessionId?.()
    return typeof id === "string" ? id : id === undefined || id === null ? "" : String(id)
  } catch {
    return ""
  }
}

function cwdOf(ctx: any): string {
  try {
    return str(ctx?.cwd)
  } catch {
    return ""
  }
}

function modeOf(ctx: any): string {
  try {
    return str(ctx?.mode)
  } catch {
    return ""
  }
}

function modelOf(ctx: any): any {
  try {
    return ctx?.model ?? undefined
  } catch {
    return undefined
  }
}

function entriesOf(ctx: any): any[] {
  try {
    const e = ctx?.sessionManager?.getEntries?.()
    return Array.isArray(e) ? e : []
  } catch {
    return []
  }
}

function entryOf(ctx: any, id: string): any {
  try {
    return id ? ctx?.sessionManager?.getEntry?.(id) : undefined
  } catch {
    return undefined
  }
}

function leafOf(ctx: any): string {
  try {
    return str(ctx?.sessionManager?.getLeafId?.())
  } catch {
    return ""
  }
}

function forkSource(ctx: any): string {
  let fd: number | undefined
  try {
    const parent = ctx?.sessionManager?.getHeader?.()?.parentSession
    if (typeof parent !== "string" || !parent) return ""
    const head = Buffer.alloc(MAX_HEADER)
    fd = openSync(parent, "r")
    const n = readSync(fd, head, 0, head.length, 0)
    const text = head.subarray(0, n).toString("utf8")
    const nl = text.indexOf("\n")
    if (nl < 0 && n === head.length) return ""
    const header = JSON.parse(nl < 0 ? text : text.slice(0, nl))
    return typeof header?.id === "string" ? header.id : ""
  } catch {
    return ""
  } finally {
    if (fd !== undefined) {
      try {
        closeSync(fd)
      } catch {}
    }
  }
}

function parentPid(pid: number): number {
  try {
    if (process.platform === "linux") {
      const stat = readFileSync(`/proc/${pid}/stat`, "utf8")
      const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ")
      return Number(fields[1]) || 0
    }
    if (process.platform === "darwin") {
      const out = execFileSync("ps", ["-o", "ppid=", "-p", String(pid)], { timeout: PS_TIMEOUT_MS, stdio: ["ignore", "pipe", "ignore"] })
      return Number(String(out).trim()) || 0
    }
  } catch {}
  return 0
}

function link(): string {
  if (st.link !== null) return st.link
  st.link = ""
  try {
    const raw = st.inherited
    const colon = raw.indexOf(":")
    if (colon <= 0) return st.link
    const pidText = raw.slice(0, colon)
    const session = raw.slice(colon + 1)
    if (!/^\d+$/.test(pidText) || !session) return st.link
    const pid = Number(pidText)
    if (!Number.isSafeInteger(pid) || pid <= 1 || pid === process.pid) return st.link
    let cur = process.ppid
    for (let i = 0; i < MAX_ANCESTORS && cur > 1; i++) {
      if (cur === pid) {
        st.link = session
        break
      }
      cur = parentPid(cur)
    }
  } catch {}
  return st.link
}

function newSession(id: string, ctx: any): Session {
  return {
    id,
    read: 0,
    mode: modeOf(ctx),
    forkedFrom: forkSource(ctx),
    parent: "",
    tools: new Map(),
    held: [],
    compact: null,
  }
}

function sight(ctx: any, viaStart = false): Session | null {
  const id = sessionIdOf(ctx)
  if (!id) return null
  const known = st.sessions.get(id)
  if (known) {
    known.mode = modeOf(ctx) || known.mode
    return known
  }
  const s = newSession(id, ctx)
  remember(st.sessions, id, s, MAX_SESSIONS)
  if (viaStart) {
    s.parent = link()
  } else {
    const model = modelOf(ctx)
    void queuedHook("session-start", { session_id: id, cwd: cwdOf(ctx), model: str(model?.id) || undefined })
  }
  setPosition(s, ctx)
  return s
}

function setPosition(s: Session, ctx: any) {
  const entries = entriesOf(ctx)
  s.read = entries.length
  if (s.parent) return
  for (let i = entries.length - 1; i >= 0; i--) {
    const e = entries[i]
    if (e && e.type === "session_info") {
      if (typeof e.name === "string" && e.name.trim() && !copiedName(ctx, e)) title(s, e)
      return
    }
  }
}

function copiedName(ctx: any, e: any): boolean {
  let header: any
  try {
    header = ctx?.sessionManager?.getHeader?.()
  } catch {}
  if (timeOf(e) < (Date.parse(header?.timestamp) || 0)) return true
  const parent = header?.parentSession
  if (typeof parent !== "string" || !parent) return false
  if (typeof e.id !== "string" || !e.id) return true
  let text: string
  try {
    text = readFileSync(parent, "utf8")
  } catch {
    return true
  }
  if (!text.includes(e.id)) return false
  for (const l of text.split("\n")) {
    if (!l.includes('"session_info"') || !l.includes(e.id)) continue
    try {
      const o = JSON.parse(l)
      if (o?.type === "session_info" && o.id === e.id) return true
    } catch {}
  }
  return false
}

function readNew(s: Session, ctx: any) {
  const entries = entriesOf(ctx)
  if (s.read > entries.length) s.read = entries.length
  const from = s.read
  s.read = entries.length
  for (let i = from; i < entries.length; i++) {
    try {
      onEntry(s, ctx, entries[i])
    } catch {}
  }
}

function onEntry(s: Session, ctx: any, e: any) {
  if (!e || typeof e !== "object" || typeof e.id !== "string" || !e.id) return
  switch (e.type) {
    case "message":
      if (e.message?.role === "user") prompt(s, e)
      return
    case "custom_message":
      customMessage(s, ctx, e)
      return
    case "session_info":
      title(s, e)
      return
    case "compaction":
      compaction(s, ctx, e)
      return
    case "usage":
      spend(s, e)
      return
  }
}

function turnOf(s: Session, ctx: any, id: string): string {
  if (s.parent) return ""
  let custom = ""
  let cur = id
  for (let i = 0; cur && i < MAX_WALK; i++) {
    const e = entryOf(ctx, cur)
    if (!e) break
    if (e.type === "message" && e.message?.role === "user") return str(e.id)
    if (!custom && e.type === "custom_message") custom = str(e.id)
    cur = str(e.parentId)
  }
  return custom
}

function prompt(s: Session, e: any) {
  const cfg = st.config!
  const text = textOf(e.message?.content)
  emitRecord(s, AGENT + ".user_prompt", cfg.includePrompts ? cut(text, MAX_TEXT) : "", {
    "pi.entry.id": e.id,
    "pi.prompt.length": text.length,
    "pi.turn.id": s.parent ? undefined : e.id,
  }, timeOf(e))
}

function customMessage(s: Session, ctx: any, e: any) {
  const cfg = st.config!
  const text = textOf(e.content)
  emitRecord(s, AGENT + ".custom_message", cfg.includePrompts && cfg.includeToolContent ? cut(text, MAX_TEXT) : "", {
    "pi.entry.id": e.id,
    "pi.prompt.length": text.length,
    "pi.turn.id": turnOf(s, ctx, e.id) || undefined,
  }, timeOf(e))
}

function title(s: Session, e: any) {
  if (s.parent) return
  const name = typeof e.name === "string" ? e.name : ""
  if (!name.trim()) return
  emitRecord(s, AGENT + ".session.title", st.config!.includePrompts ? name : "", { "pi.entry.id": e.id }, timeOf(e))
}

function usageAttrs(u: any, failed: boolean): Record<string, unknown> {
  const out: Record<string, unknown> = {}
  if (!u || typeof u !== "object") return out
  const count = (key: string, v: unknown) => {
    const n = num(v)
    if (n !== undefined && !(failed && n === 0)) out[key] = n
  }
  count("gen_ai.usage.input_tokens", u.input)
  count("gen_ai.usage.output_tokens", u.output)
  count("gen_ai.usage.cache_read.input_tokens", u.cacheRead)
  count("gen_ai.usage.cache_creation.input_tokens", u.cacheWrite)
  count("gen_ai.usage.reasoning.output_tokens", u.reasoning)
  const fromProvider = typeof u.cost?.totalFromProvider === "boolean" ? (u.cost.totalFromProvider as boolean) : undefined
  const total = num(u.cost?.total)
  if (total !== undefined && (!failed || total > 0 || fromProvider === true)) out["gen_ai.usage.total_cost"] = double(total)
  if (fromProvider !== undefined) out["pi.cost.from_provider"] = fromProvider
  return out
}

function oauth(ctx: any, provider: unknown, model: unknown): boolean | undefined {
  try {
    const m = ctx?.model
    if (!m || m.provider !== provider || m.id !== model) return undefined
    const v = ctx?.modelRegistry?.isUsingOAuth?.(m)
    return typeof v === "boolean" ? v : undefined
  } catch {
    return undefined
  }
}

function compaction(s: Session, ctx: any, e: any) {
  const cfg = st.config!
  const kept = s.compact
  s.compact = null
  const end = timeOf(e)
  const start = kept && kept.at <= end ? kept.at : end
  const model = e.fromHook === true ? undefined : modelOf(ctx)
  const provider = model ? str(model.provider) : ""
  const modelId = model ? str(model.id) : ""
  const summary = typeof e.summary === "string" ? e.summary : ""
  emitSpan(s, callSpanId(s.id, e.id), modelId ? "chat " + modelId : "chat", SPAN_KIND_CLIENT, start, end, {
    "gen_ai.operation.name": "chat",
    "pi.call.id": e.id,
    "pi.call.kind": "compaction",
    "gen_ai.provider.name": provider,
    "gen_ai.request.model": modelId,
    ...usageAttrs(e.usage, false),
    "pi.auth.oauth": modelId ? oauth(ctx, provider, modelId) : undefined,
    "pi.compaction.reason": kept?.reason || undefined,
    "pi.compaction.tokens_before": num(e.tokensBefore),
    "pi.compaction.summary": cfg.includePrompts && cfg.includeToolContent && summary ? cut(summary, MAX_TEXT) : undefined,
  }, false)
}

function spend(s: Session, e: any) {
  const t = timeOf(e)
  const model = str(e.model)
  emitSpan(s, callSpanId(s.id, e.id), model ? "chat " + model : "chat", SPAN_KIND_CLIENT, t, t, {
    "gen_ai.operation.name": "chat",
    "pi.call.id": e.id,
    "pi.call.kind": str(e.kind) || undefined,
    "gen_ai.provider.name": str(e.provider),
    "gen_ai.request.model": model,
    ...usageAttrs(e.usage, false),
  }, false)
}

function chat(s: Session, ctx: any, m: any, callId: string, turn: string) {
  if (!m || typeof m !== "object") return
  const cfg = st.config!
  const stop = str(m.stopReason)
  const failed = stop === "error" || stop === "aborted"
  const start = num(m.timestamp) ?? Date.now()
  const end = start + (num(m.durationMs) ?? 0)
  const text = textOf(m.content)
  const model = str(m.model)
  const error = typeof m.errorMessage === "string" ? m.errorMessage : ""
  emitSpan(s, callSpanId(s.id, callId), "chat " + model, SPAN_KIND_CLIENT, start, end, {
    "gen_ai.operation.name": "chat",
    "pi.call.id": callId,
    "pi.turn.id": turn,
    "gen_ai.provider.name": str(m.provider),
    "gen_ai.request.model": model,
    "gen_ai.response.model": str(m.responseModel),
    "gen_ai.response.id": str(m.responseId),
    "gen_ai.response.finish_reasons": stop,
    "pi.thinking_level": str(m.thinkingLevel),
    ...usageAttrs(m.usage, failed),
    "pi.auth.oauth": oauth(ctx, m.provider, m.model),
    "pi.completion.length": text.length > 0 ? text.length : undefined,
    "gen_ai.completion": cfg.includePrompts && text ? cut(text, MAX_TEXT) : undefined,
    "pi.error.message": stop === "error" && cfg.includePrompts && cfg.includeToolContent && error ? cut(error, MAX_ERROR) : undefined,
  }, stop === "error")
}

function issuer(ctx: any, toolCallId: string): string {
  let cur = leafOf(ctx)
  for (let i = 0; cur && i < MAX_ISSUER_WALK; i++) {
    const e = entryOf(ctx, cur)
    if (!e) return ""
    const content = e.type === "message" && e.message?.role === "assistant" ? e.message.content : undefined
    if (Array.isArray(content) && content.some((p: any) => p && p.type === "toolCall" && p.id === toolCallId)) return str(e.id)
    cur = str(e.parentId)
  }
  return ""
}

function sendTool(s: Session, ctx: any, h: Held, callId: string, turn: string) {
  const id = qualify(s.id, callId, h.toolCallId)
  emitSpan(s, toolSpanId(id), "execute_tool " + h.name, SPAN_KIND_INTERNAL, h.start, h.end, {
    "gen_ai.operation.name": "execute_tool",
    "gen_ai.tool.name": h.name,
    "gen_ai.tool.call.id": id,
    "pi.call.id": callId,
    "pi.turn.id": turn,
    ...h.attrs,
  }, h.error)
}

async function hostVersion(): Promise<string> {
  let host: any
  try {
    host = await import("@earendil-works/pi-coding-agent")
  } catch {
    return ""
  }
  const dir = host?.CONFIG_DIR_NAME
  if (typeof dir === "string") {
    if (dir !== ".pi") return ""
  } else {
    try {
      await import("@oh-my-pi/pi-utils")
      return ""
    } catch {}
  }
  const version = typeof host?.VERSION === "string" ? host.VERSION : ""
  return atLeast(version, MIN_PI) ? version : ""
}

export default async function (pi: any) {
  if (!CONFIG) return
  if (!pi || typeof pi.on !== "function") return
  const version = await hostVersion()
  if (!version) return
  st.config = CONFIG
  st.version = version

  const on = (name: string, fn: (event: any, ctx: any) => unknown) =>
    pi.on(name, (event: any, ctx: any) => {
      try {
        const r: any = fn(event, ctx)
        return r && typeof r.then === "function" ? r.then(() => undefined, () => undefined) : undefined
      } catch {
        return undefined
      }
    })

  on("session_start", (event, ctx) => {
    warmAuth()
    const id = sessionIdOf(ctx)
    if (!id) return
    if (str(event?.reason) === "reload" && st.sessions.has(id)) {
      sight(ctx, true)
      return
    }
    try {
      process.env.TERMA_PI_PARENT = process.pid + ":" + id
    } catch {}
    const known = st.sessions.get(id)
    const s = known ?? sight(ctx, true)!
    s.compact = null
    if (known) {
      s.mode = modeOf(ctx) || s.mode
      s.parent = link()
      setPosition(s, ctx)
    }
    const model = modelOf(ctx)
    return queuedHook("session-start", {
      session_id: id,
      cwd: cwdOf(ctx),
      model: str(model?.id) || undefined,
      reason: str(event?.reason) || undefined,
      parent_session_id: s.parent || undefined,
    })
  })

  on("input", (_event, ctx) => {
    sight(ctx)
  })

  on("before_agent_start", (_event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    void queuedHook("prompt", { session_id: s.id, cwd: cwdOf(ctx) })
  })

  on("turn_end", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    readNew(s, ctx)
    const callId = str(event?.messageEntryId)
    if (!callId) return
    const turn = turnOf(s, ctx, callId)
    chat(s, ctx, event?.message, callId, turn)
    const held = s.held
    s.held = []
    for (const h of held) sendTool(s, ctx, h, callId, turn)
  })

  on("agent_settled", (_event, ctx) => {
    const s = sight(ctx)
    if (s) readNew(s, ctx)
    void flush()
  })

  on("session_info_changed", (_event, ctx) => {
    const s = sight(ctx)
    if (s) readNew(s, ctx)
  })

  on("session_before_compact", (event, ctx) => {
    const s = sight(ctx)
    if (s) s.compact = { reason: str(event?.reason), at: Date.now() }
  })

  on("session_compact", (_event, ctx) => {
    const s = sight(ctx)
    if (s) readNew(s, ctx)
  })

  on("session_compact_failed", (_event, ctx) => {
    const s = sight(ctx)
    if (s) s.compact = null
  })

  on("tool_call", (event, ctx) => {
    sight(ctx)
    if (str(event?.toolName) !== "bash" || st.hooks.pending === 0) return
    return within(st.hooks.queue, HOOK_TIMEOUT_MS + HOOK_KILL_GRACE_MS + 500, undefined)
  })

  on("tool_execution_start", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    const id = str(event?.toolCallId)
    if (!id) return
    const name = str(event?.toolName)
    const parent = str(event?.parentToolCallId)
    const entry = parent ? (s.tools.get(parent)?.entry ?? "") : issuer(ctx, id)
    const files = filesOf(name, event?.args, cwdOf(ctx))
    remember(s.tools, id, { name, args: event?.args, start: Date.now(), entry, files }, MAX_TOOLS)
  })

  on("tool_result", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    const id = str(event?.toolCallId)
    const t = id ? s.tools.get(id) : undefined
    if (t && event?.input !== undefined) {
      t.args = event.input
      t.files = filesOf(t.name, event.input, cwdOf(ctx))
    }
    const tool = str(event?.toolName)
    if (!EDIT_TOOLS.has(tool) || event?.isError !== false) return
    const cwd = cwdOf(ctx)
    const files = filesOf(tool, event?.input, cwd)
    if (!files) return
    const entry = t?.entry ?? ""
    void queuedHook("file-edit", {
      session_id: s.id,
      cwd,
      tool,
      files,
      tool_call_id: entry ? qualify(s.id, entry, id) : undefined,
      parent_session_id: s.parent || undefined,
    })
  })

  on("tool_execution_end", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    const id = str(event?.toolCallId)
    if (!id) return
    const t = s.tools.get(id)
    s.tools.delete(id)
    const cfg = st.config!
    const end = Date.now()
    const duration = num(event?.durationMs)
    const start = duration !== undefined ? end - duration : (t?.start ?? end)
    const isError = event?.isError === true
    const r = event?.result && typeof event.result === "object" ? event.result : {}
    const toolName = str(event?.toolName) || t?.name || ""
    const mcp = toolName.startsWith("mcp__") || MCP_RESOURCE_TOOLS.has(toolName)
    const server = mcp ? r.details?.server : undefined
    const mcpTool = mcp ? r.details?.tool : undefined
    s.held.push({
      toolCallId: id,
      entry: t?.entry ?? "",
      name: str(event?.toolName) || t?.name || "",
      start,
      end,
      error: isError,
      attrs: {
        "pi.tool.outcome": !isError ? "ok" : duration !== undefined ? "error" : "not_run",
        "pi.tool.exit_code": num(r.structuredContent?.exit_code),
        "pi.mcp.server": typeof server === "string" ? cut(server, MAX_MCP_NAME) : undefined,
        "pi.mcp.tool": typeof mcpTool === "string" ? cut(mcpTool, MAX_MCP_NAME) : undefined,
        "pi.tool.files": cfg.includeToolContent ? (t?.files ?? undefined) : undefined,
        "gen_ai.tool.call.arguments": cfg.includeToolContent && t && t.args !== undefined ? cut(JSON.stringify(t.args), MAX_TOOL_CONTENT) : undefined,
        "gen_ai.tool.call.result": cfg.includeToolContent ? cut(textOf(r.content), MAX_TOOL_CONTENT) : undefined,
      },
    })
    if (s.held.length > MAX_HELD) s.held.shift()
  })

  on("session_shutdown", async (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    readNew(s, ctx)
    if (str(event?.reason) === "reload") {
      await within(flush(), EXIT_MS, undefined, true)
      return
    }
    const held = s.held
    s.held = []
    for (const h of held) if (h.entry) sendTool(s, ctx, h, h.entry, turnOf(s, ctx, h.entry))
    s.tools.clear()
    const end = queuedHook("session-end", { session_id: s.id, cwd: cwdOf(ctx) })
    await within(Promise.all([end, flush()]), EXIT_MS, [false, undefined], true)
  })
}
