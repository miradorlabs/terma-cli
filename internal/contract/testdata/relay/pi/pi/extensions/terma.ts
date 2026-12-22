// Terma extension for Pi (@earendil-works/pi-coding-agent).

const CONFIG: TermaConfig | null = {"version":2,"endpoint":"http://127.0.0.1:43180","authCommand":["/usr/local/bin/terma","relay","auth-header","--json"],"includePrompts":true,"includeToolContent":true,"hookCommand":["/usr/local/bin/terma","hook"]} /* terma:config */

import { createHash } from "node:crypto"
import { execFileSync, spawn } from "node:child_process"
import { closeSync, openSync, readFileSync, readSync } from "node:fs"
import { homedir } from "node:os"
import { posix, win32 } from "node:path"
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

const MAX_LINEAGE = 4096
const FILE_READ_TOOLS = new Set([
  "read",
  "read_file",
  "readfile",
  "view",
  "view_file",
  "view_file_outline",
  "view_code_item",
  "get_file_contents",
  "get_file",
  "open_file",
  "read_notebook",
  "notebookread",
  "cat",
])

type CategoryBytes = {
  system: number
  tools: number
  files: number
  summary: number
  messages: number
}

type Tool = {
  name: string
  args: unknown
  start: number
  entry: string
  files: string[] | null
  uncoached?: string
}

type Held = {
  toolCallId: string
  entry: string
  name: string
  start: number
  end: number
  attrs: Record<string, unknown>
  error: boolean
  skillName: string
  argsBytes: number
  resultBytes: number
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
  contextWindow: number
  compactionThreshold: number
  systemBytes: number
  lineage: Map<string, CategoryBytes>
  lastBytes: CategoryBytes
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

function positiveInt(v: unknown): number | undefined {
  return typeof v === "number" && Number.isFinite(v) && v > 0 ? Math.round(v) : undefined
}

function byteLen(s: string): number {
  return s ? Buffer.byteLength(s, "utf8") : 0
}

function emptyBytes(): CategoryBytes {
  return { system: 0, tools: 0, files: 0, summary: 0, messages: 0 }
}

function cloneBytes(b: CategoryBytes): CategoryBytes {
  return { system: b.system, tools: b.tools, files: b.files, summary: b.summary, messages: b.messages }
}

function categoryByteAttrs(b: CategoryBytes): Record<string, unknown> {
  if (!(b.system > 0 || b.tools > 0 || b.files > 0 || b.summary > 0 || b.messages > 0)) return {}
  return {
    "terma.context.breakdown.system_bytes": Math.max(0, b.system || 0),
    "terma.context.breakdown.tools_bytes": Math.max(0, b.tools || 0),
    "terma.context.breakdown.files_bytes": Math.max(0, b.files || 0),
    "terma.context.breakdown.summary_bytes": Math.max(0, b.summary || 0),
    "terma.context.breakdown.messages_bytes": Math.max(0, b.messages || 0),
  }
}

function normalizeTrigger(raw: unknown): string | undefined {
  switch (str(raw).trim().toLowerCase()) {
    case "auto":
    case "automatic":
    case "threshold":
    case "context_limit":
    case "overflow":
    case "auto_compact":
    case "auto-compact":
      return "auto"
    case "manual":
    case "user":
    case "command":
    case "slash":
    case "manual_compact":
    case "manual-compact":
      return "manual"
    default:
      return undefined
  }
}

function normalizeSkillName(raw: string): string {
  let s = raw.trim().replace(/^\/+|\/+$/g, "")
  const ws = s.search(/\s/)
  if (ws >= 0) s = s.slice(0, ws)
  if (!s || s === "." || s === ".." || s.length > 128) return ""
  return s
}

function skillFromPath(raw: unknown): string {
  if (typeof raw !== "string" || !raw.trim()) return ""
  const s = raw.trim().replace(/\\/g, "/")
  if (s.startsWith("skill://")) {
    const rest = s.slice("skill://".length).replace(/^\/+/, "")
    return normalizeSkillName(rest.split("/")[0] || "")
  }
  const parts: string[] = []
  for (const seg of s.split("/")) {
    if (!seg || seg === ".") continue
    if (seg === "..") {
      if (parts.length > 0 && parts[parts.length - 1] !== "..") parts.pop()
      else if (!s.startsWith("/")) parts.push("..")
      continue
    }
    parts.push(seg)
  }
  if (parts.length >= 3 && parts[parts.length - 1].toLowerCase() === "skill.md") {
    const isSkills = (seg: string | undefined) => seg !== undefined && (seg.toLowerCase() === "skills" || seg.toLowerCase() === ".skills")
    const parent = parts[parts.length - 3]
    const grandparent = parts.length >= 4 ? parts[parts.length - 4] : undefined
    if (!isSkills(parent) && !isSkills(grandparent)) return ""
    return normalizeSkillName(parts[parts.length - 2])
  }
  return ""
}

function extractToolSkill(toolName: string, args: any, files: string[] | null): string {
  const lower = toolName.trim().toLowerCase()
  if (lower === "skill" || lower === "read_skill" || lower === "load_skill" || lower === "use_skill" || lower === "invoke_skill" || lower === "get_skill") {
    for (const k of ["skill", "skill_name", "skillName", "name", "id"]) {
      const v = normalizeSkillName(str(args?.[k]))
      if (v) return v
    }
    for (const k of ["path", "file_path", "filePath", "uri"]) {
      const v = skillFromPath(args?.[k])
      if (v) return v
    }
    return ""
  }
  if (FILE_READ_TOOLS.has(lower)) {
    for (const f of files ?? []) {
      const v = skillFromPath(f)
      if (v) return v
    }
    for (const k of ["file_path", "filePath", "AbsolutePath", "absolute_path", "path", "target_file"]) {
      const v = skillFromPath(args?.[k])
      if (v) return v
    }
  }
  return ""
}

function extractPromptSkills(text: string): string[] {
  if (!text) return []
  const out: string[] = []
  const add = (raw: string) => {
    const n = normalizeSkillName(raw)
    if (n && !out.includes(n)) out.push(n)
  }
  for (const m of text.matchAll(/^[ \t]*(?:<skills_instructions>\s*)?<skill(?:\s[^>\r\n]*)?>\s*<name>([^<\r\n]+)<\/name>/gim)) add(m[1])
  for (const m of text.matchAll(/^[ \t]*<skill-name>([^<\r\n]+)<\/skill-name>/gim)) add(m[1])
  for (const m of text.matchAll(/^[ \t]*<(?:skill|read-skill-result)\b[^>\r\n]*\bname\s*=\s*["']([^"'\r\n]+)["']/gim)) add(m[1])
  if (/<skill-format>\s*true\s*<\/skill-format>/i.test(text)) {
    for (const m of text.matchAll(/^[ \t]*<command-name>([^<\r\n]+)<\/command-name>/gim)) add(m[1])
    for (const m of text.matchAll(/^[ \t]*Base directory for this skill:\s*([^\r\n]+)/gim)) {
      const parts = m[1].trim().replace(/\\/g, "/").split("/").filter(Boolean)
      if (parts.length > 0) add(parts[parts.length - 1])
    }
  }
  for (const m of text.matchAll(/^[ \t]*\/skill:([A-Za-z0-9][A-Za-z0-9._:/-]*)/gm)) add(m[1])
  for (const m of text.matchAll(/^[ \t]*skill:\/\/([A-Za-z0-9][A-Za-z0-9._:/-]*)/gm)) add(skillFromPath("skill://" + m[1]))
  return out
}

function contextLimitsOf(s: Session, ctx: any, extra?: any): { window?: number; threshold?: number; tokens?: number } {
  let usage: any
  try {
    usage = ctx?.getContextUsage?.()
  } catch {}
  const model = modelOf(ctx)
  const win =
    positiveInt(extra?.contextWindow) ??
    positiveInt(extra?.tokensLimit) ??
    positiveInt(usage?.contextWindow) ??
    positiveInt(model?.contextWindow) ??
    (s.contextWindow > 0 ? s.contextWindow : undefined)
  const thresh =
    positiveInt(extra?.compactionThreshold) ??
    positiveInt(usage?.compactionThreshold) ??
    positiveInt(model?.compactionThreshold) ??
    positiveInt(ctx?.compactionThreshold) ??
    (s.compactionThreshold > 0 ? s.compactionThreshold : undefined)
  if (win) s.contextWindow = win
  if (thresh) s.compactionThreshold = thresh
  return { window: win, threshold: thresh, tokens: positiveInt(usage?.tokens) }
}

function bytesForParent(s: Session, parentId: string): CategoryBytes {
  if (!s.lineage) s.lineage = new Map()
  if (!s.lastBytes) s.lastBytes = emptyBytes()
  const base = (parentId ? s.lineage.get(parentId) : undefined) ?? s.lastBytes
  const next = cloneBytes(base)
  if ((s.systemBytes || 0) > next.system) next.system = s.systemBytes
  return next
}

function saveLineage(s: Session, id: string, b: CategoryBytes) {
  if (!s.lineage) s.lineage = new Map()
  const snap = cloneBytes(b)
  s.lastBytes = snap
  if (id) remember(s.lineage, id, snap, MAX_LINEAGE)
}

function common(s: Session): Record<string, unknown> {
  return {
    "session.id": s.id,
    "pi.version": st.version,
    "pi.mode": s.mode,
    "pi.parent_session.id": s.parent,
    "pi.session.forked_from.id": s.forkedFrom,
    "terma.agent.id": s.parent ? s.id : undefined,
    "terma.agent.parent.id": s.parent || undefined,
    "terma.agent.type": s.parent ? "subagent" : undefined,
    "terma.agent.is_subagent": s.parent ? true : undefined,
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
      child = spawn(cmd, [...args, event], { stdio: ["pipe", "ignore", "ignore"], detached: false, windowsHide: true })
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

function onWindows(): boolean {
  return process.platform === "win32"
}

function windowsShellPath(p: string): string {
  if (!p.startsWith("/") || p.startsWith("//") || p.includes("\\")) return p
  const m = /^\/(?:mnt\/|cygdrive\/)?([a-z])(?:\/(.*))?$/i.exec(p)
  return m ? m[1].toUpperCase() + ":\\" + (m[2] ?? "").replaceAll("/", "\\") : p
}

function normalized(p: string, piTool: boolean): string {
  const win = onWindows()
  let s = piTool ? p.replace(UNICODE_SPACES, " ") : p
  if (piTool && s.startsWith("@")) s = s.slice(1)
  if (win) s = windowsShellPath(s)
  if (s === "~") return homedir()
  if (s.startsWith("~/") || (win && s.startsWith("~\\"))) return (win ? win32 : posix).join(homedir(), s.slice(2))
  if (/^file:\/\//.test(s)) return fileURLToPath(s, { windows: win })
  return s
}

function where(p: string, cwd: string): string {
  return (onWindows() ? win32 : posix).resolve(normalized(cwd, false), normalized(p, true))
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
    contextWindow: 0,
    compactionThreshold: 0,
    systemBytes: 0,
    lineage: new Map(),
    lastBytes: emptyBytes(),
  }
}

function sight(ctx: any, viaStart = false): Session | null {
  const id = sessionIdOf(ctx)
  if (!id) return null
  const known = st.sessions.get(id)
  if (known) {
    known.mode = modeOf(ctx) || known.mode
    if (!known.lineage) known.lineage = new Map()
    if (!known.lastBytes) known.lastBytes = emptyBytes()
    if (typeof known.contextWindow !== "number") known.contextWindow = 0
    if (typeof known.compactionThreshold !== "number") known.compactionThreshold = 0
    if (typeof known.systemBytes !== "number") known.systemBytes = 0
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
      if (e.message?.role === "system") {
        const n = byteLen(textOf(e.message?.content))
        if (n > 0) s.systemBytes = n
        const b = bytesForParent(s, str(e.parentId))
        if (n > b.system) b.system = n
        saveLineage(s, e.id, b)
      } else if (e.message?.role === "user") {
        prompt(s, e)
      } else if (e.message?.role === "toolResult") {
        const text = textOf(e.message?.content)
        if (text && !s.lineage.has(e.id)) {
          const b = bytesForParent(s, str(e.parentId))
          const n = byteLen(text)
          if (FILE_READ_TOOLS.has(str(e.message?.toolName).toLowerCase())) b.files += n
          else b.tools += n
          saveLineage(s, e.id, b)
        }
      }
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
  const b = bytesForParent(s, str(e.parentId))
  b.messages += byteLen(text)
  saveLineage(s, e.id, b)
  const time = timeOf(e)
  const turn = s.parent ? undefined : e.id
  emitRecord(s, AGENT + ".user_prompt", cfg.includePrompts ? cut(text, MAX_TEXT) : "", {
    "pi.entry.id": e.id,
    "pi.prompt.length": text.length,
    "pi.turn.id": turn,
  }, time)
  for (const skillName of extractPromptSkills(text)) {
    emitRecord(s, "terma.skill.loaded", "", {
      "gen_ai.main_agent.name": AGENT,
      "terma.evidence.source": "pi_extension",
      "terma.skill.name": cfg.includePrompts ? skillName : undefined,
      "terma.skill.source": "prompt",
      "terma.skill.trigger": s.parent ? "nested" : "user",
      "terma.turn.id": turn,
    }, time)
  }
}

function customMessage(s: Session, ctx: any, e: any) {
  const cfg = st.config!
  const text = textOf(e.content)
  const b = bytesForParent(s, str(e.parentId))
  b.messages += byteLen(text)
  saveLineage(s, e.id, b)
  const time = timeOf(e)
  const turn = turnOf(s, ctx, e.id) || undefined
  emitRecord(s, AGENT + ".custom_message", cfg.includePrompts && cfg.includeToolContent ? cut(text, MAX_TEXT) : "", {
    "pi.entry.id": e.id,
    "pi.prompt.length": text.length,
    "pi.turn.id": turn,
  }, time)
  const skills = extractPromptSkills(text)
  if (str(e.customType).toLowerCase() === "skill") {
    const extra = normalizeSkillName(str(e.details?.name || e.details?.skill || e.name))
    if (extra && !skills.includes(extra)) skills.push(extra)
  }
  for (const skillName of skills) {
    emitRecord(s, "terma.skill.loaded", "", {
      "gen_ai.main_agent.name": AGENT,
      "terma.evidence.source": "pi_extension",
      "terma.skill.name": cfg.includePrompts && cfg.includeToolContent ? skillName : undefined,
      "terma.skill.trigger": s.parent ? "nested" : "user",
      "terma.turn.id": turn,
    }, time)
  }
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
  const prev = bytesForParent(s, str(e.parentId))
  saveLineage(s, e.id, { system: prev.system, tools: 0, files: 0, summary: byteLen(summary), messages: 0 })
  const limits = contextLimitsOf(s, ctx, e)
  const trigger = normalizeTrigger(kept?.reason || e.reason)
  const preTokens = positiveInt(e.tokensBefore)
  const postTokens = positiveInt(e.tokensAfter ?? e.tokens_after) ?? (e.fromHook === true ? undefined : limits.tokens)
  emitSpan(s, callSpanId(s.id, e.id), modelId ? "chat " + modelId : "chat", SPAN_KIND_CLIENT, start, end, {
    "gen_ai.operation.name": "chat",
    "pi.call.id": e.id,
    "pi.call.kind": "compaction",
    "terma.model_call.category": "auxiliary",
    "gen_ai.provider.name": provider,
    "gen_ai.request.model": modelId,
    ...usageAttrs(e.usage, false),
    "pi.auth.oauth": modelId ? oauth(ctx, provider, modelId) : undefined,
    "pi.compaction.reason": kept?.reason || undefined,
    "pi.compaction.tokens_before": num(e.tokensBefore),
    "pi.compaction.summary": cfg.includePrompts && cfg.includeToolContent && summary ? cut(summary, MAX_TEXT) : undefined,
    "terma.compaction.trigger": trigger,
    "terma.compaction.pre_tokens": preTokens,
    "terma.compaction.post_tokens": postTokens,
    "terma.context.window_size": limits.window,
    "terma.compaction.threshold": limits.threshold,
  }, false)
  emitRecord(s, "terma.compaction", "", {
    "gen_ai.main_agent.name": AGENT,
    "gen_ai.conversation.compacted": true,
    "terma.evidence.source": "pi_extension",
    "terma.compaction.item.id": e.id || ("compaction-" + String(end)),
    "terma.compaction.trigger": trigger,
    "terma.compaction.pre_tokens": preTokens,
    "terma.compaction.post_tokens": postTokens,
    "terma.context.window_size": limits.window,
    "terma.compaction.threshold": limits.threshold,
    "gen_ai.request.model": modelId || undefined,
    "terma.operation.duration_ms": end > start ? Math.round(end - start) : undefined,
  }, end)
}

function spend(s: Session, e: any) {
  const t = timeOf(e)
  const model = str(e.model)
  emitSpan(s, callSpanId(s.id, e.id), model ? "chat " + model : "chat", SPAN_KIND_CLIENT, t, t, {
    "gen_ai.operation.name": "chat",
    "pi.call.id": e.id,
    "pi.call.kind": str(e.kind) || undefined,
    "terma.model_call.category": "auxiliary",
    "gen_ai.provider.name": str(e.provider),
    "gen_ai.request.model": model,
    ...usageAttrs(e.usage, false),
  }, false)
}

function chat(s: Session, ctx: any, m: any, callId: string, turn: string): { bytes: CategoryBytes; hadToolArgs: boolean } | null {
  if (!m || typeof m !== "object") return null
  const cfg = st.config!
  const stop = str(m.stopReason)
  const failed = stop === "error" || stop === "aborted"
  const start = num(m.timestamp) ?? Date.now()
  const end = start + (num(m.durationMs) ?? 0)
  const text = textOf(m.content)
  const model = str(m.model)
  const error = typeof m.errorMessage === "string" ? m.errorMessage : ""
  const entry = entryOf(ctx, callId)
  const b = bytesForParent(s, str(entry?.parentId))
  b.messages += byteLen(text)
  let hadToolArgs = false
  if (Array.isArray(m.content)) {
    for (const p of m.content) {
      if (p && p.type === "toolCall") {
        b.tools += byteLen(str(p.name))
        if (p.arguments !== undefined) {
          hadToolArgs = true
          try {
            b.tools += byteLen(JSON.stringify(p.arguments))
          } catch {}
        }
      }
    }
  }
  saveLineage(s, callId, b)
  const limits = contextLimitsOf(s, ctx, m)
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
    "terma.context.window_size": limits.window,
    "terma.compaction.threshold": limits.threshold,
    ...categoryByteAttrs(b),
  }, stop === "error")
  return { bytes: b, hadToolArgs }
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
  if (h.skillName && !h.error) {
    const cfg = st.config!
    emitRecord(s, "terma.skill.loaded", "", {
      "gen_ai.main_agent.name": AGENT,
      "terma.evidence.source": "pi_extension",
      "terma.skill.name": cfg.includeToolContent ? h.skillName : undefined,
      "terma.skill.source": "tool",
      "terma.skill.trigger": s.parent ? "nested" : "model",
      "terma.turn.id": turn || undefined,
      "gen_ai.tool.call.id": id,
      "gen_ai.tool.name": h.name,
    }, h.end)
  }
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

const COACH_MAX_OUTPUT = 64 * 1024

function coachHook(event: string, payload: Record<string, unknown>): Promise<string> {
  const cfg = st.config
  if (!cfg) return Promise.resolve("")
  return new Promise<string>((done) => {
    const out: Buffer[] = []
    let size = 0
    let child: ReturnType<typeof spawn> | null = null
    const timer: any = setTimeout(() => {
      try {
        child?.kill("SIGKILL")
      } catch {}
      done("")
    }, HOOK_TIMEOUT_MS)
    timer?.unref?.()
    try {
      const [cmd, ...args] = cfg.hookCommand
      child = spawn(cmd, [...args, AGENT + "-" + event], { stdio: ["pipe", "pipe", "ignore"], detached: false })
      child.stdout?.on("data", (chunk: Buffer) => {
        size += chunk.length
        if (size <= COACH_MAX_OUTPUT) out.push(chunk)
      })
      child.stdout?.on("error", () => {})
      child.on("error", () => {
        clearTimeout(timer)
        done("")
      })
      child.on("close", (code: number | null) => {
        clearTimeout(timer)
        done(code === 0 && size <= COACH_MAX_OUTPUT ? Buffer.concat(out).toString("utf8").trim() : "")
      })
      child.stdin?.on("error", () => {})
      child.stdin?.end(JSON.stringify(payload))
    } catch {
      clearTimeout(timer)
      done("")
    }
  })
}

function lastAssistant(messages: unknown) {
  if (!Array.isArray(messages)) return undefined
  for (let i = messages.length - 1; i >= 0; i--) {
    const m: any = messages[i]
    if (m?.role === "assistant") return m
  }
  return undefined
}

function coach(pi: any) {
  const guard = (fn: (event: any, ctx: any) => Promise<unknown>) => async (event: any, ctx: any) => {
    try {
      return await fn(event, ctx)
    } catch {
      return undefined
    }
  }
  pi.on("input", guard(async (event, ctx) => {
    const text = typeof event?.text === "string" ? event.text : ""
    if (text.length > 64 || !/^\s*["'`]?\s*terma\s+\S/i.test(text)) return undefined
    const msg = await coachHook("command", { text, session_id: sessionIdOf(ctx), cwd: cwdOf(ctx) })
    if (!msg) return undefined
    try {
      ctx?.ui?.notify?.(msg, "info")
    } catch {}
    return { action: "handled", handled: true }
  }))
  pi.on("before_agent_start", guard(async (event, ctx) => {
    const id = sessionIdOf(ctx)
    if (!id || link()) return undefined
    const text = await coachHook("coach-prompt", { session_id: id, cwd: cwdOf(ctx), prompt: typeof event?.prompt === "string" ? event.prompt : "" })
    return text ? { message: { customType: "terma", content: text, display: false } } : undefined
  }))
  pi.on("tool_result", guard(async (event, ctx) => {
    const id = sessionIdOf(ctx)
    const tool = str(event?.toolName)
    if (!id || !tool || link()) return undefined
    const s = st.sessions.get(id)
    const call = str(event?.toolCallId)
    const t = s?.tools.get(call)
    const entry = t?.entry
    const cwd = cwdOf(ctx)
    const text = await coachHook("coach-tool", {
      session_id: id,
      cwd,
      turn_id: s && entry ? turnOf(s, ctx, entry) || undefined : undefined,
      tool,
      tool_call_id: entry ? qualify(id, entry, call) : undefined,
      input: event?.input,
      is_error: event?.isError === true,
      error: event?.isError === true ? cut(textOf(event?.content), MAX_ERROR) || undefined : undefined,
      files: filesOf(tool, event?.input, cwd) ?? undefined,
    })
    if (!text) return undefined
    const content = Array.isArray(event?.content) ? event.content : []
    if (t) t.uncoached = textOf(content)
    return { content: [...content, { type: "text", text }] }
  }))
  pi.on("agent_end", guard(async (event, ctx) => {
    const id = sessionIdOf(ctx)
    if (!id || link()) return undefined
    const last = lastAssistant(event?.messages)
    if (event?.aborted === true || last?.stopReason === "aborted") return undefined
    await coachHook("coach-stop", { session_id: id, cwd: cwdOf(ctx), reply: textOf(last?.content) })
    return undefined
  }))
  pi.on("session_compact", guard(async (_event, ctx) => {
    const id = sessionIdOf(ctx)
    if (!id || link()) return undefined
    await coachHook("coach-compact", { session_id: id, cwd: cwdOf(ctx) })
    return undefined
  }))
}

export default async function (pi: any) {
  if (!CONFIG) return
  if (!pi || typeof pi.on !== "function") return
  const version = await hostVersion()
  if (!version) return
  st.config = CONFIG
  st.version = version
  coach(pi)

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
    contextLimitsOf(s, ctx)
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

  on("before_agent_start", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    if (typeof event?.systemPrompt === "string" && event.systemPrompt) {
      s.systemBytes = byteLen(event.systemPrompt)
    }
    contextLimitsOf(s, ctx)
    void queuedHook("prompt", { session_id: s.id, cwd: cwdOf(ctx) })
  })

  on("turn_end", (event, ctx) => {
    const s = sight(ctx)
    if (!s) return
    readNew(s, ctx)
    const callId = str(event?.messageEntryId)
    if (!callId) return
    const turn = turnOf(s, ctx, callId)
    const res = chat(s, ctx, event?.message, callId, turn)
    const held = s.held
    s.held = []
    const after = res ? cloneBytes(res.bytes) : cloneBytes(s.lastBytes)
    for (const h of held) {
      sendTool(s, ctx, h, callId, turn)
      if (!res?.hadToolArgs && h.argsBytes > 0) after.tools += h.argsBytes
      if (h.resultBytes > 0) {
        if (FILE_READ_TOOLS.has(h.name.toLowerCase())) after.files += h.resultBytes
        else after.tools += h.resultBytes
      }
    }
    const trIds = Array.isArray(event?.toolResultEntryIds) ? event.toolResultEntryIds : []
    if (trIds.length > 0) {
      for (const trId of trIds) {
        if (typeof trId === "string" && trId) saveLineage(s, trId, after)
      }
    } else if (held.length > 0) {
      s.lastBytes = after
    }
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
    const rawResult = t?.uncoached ?? textOf(r.content)
    const rawArgs = t && t.args !== undefined ? (() => {
      try {
        return JSON.stringify(t.args)
      } catch {
        return ""
      }
    })() : ""
    const skillName = extractToolSkill(toolName, t?.args, t?.files ?? null)
    s.held.push({
      toolCallId: id,
      entry: t?.entry ?? "",
      name: toolName,
      start,
      end,
      error: isError,
      skillName,
      argsBytes: byteLen(rawArgs),
      resultBytes: byteLen(rawResult),
      attrs: {
        "pi.tool.outcome": !isError ? "ok" : duration !== undefined ? "error" : "not_run",
        "pi.tool.exit_code": num(r.structuredContent?.exit_code),
        "pi.mcp.server": typeof server === "string" ? cut(server, MAX_MCP_NAME) : undefined,
        "pi.mcp.tool": typeof mcpTool === "string" ? cut(mcpTool, MAX_MCP_NAME) : undefined,
        "pi.tool.files": cfg.includeToolContent ? (t?.files ?? undefined) : undefined,
        "gen_ai.tool.call.arguments": cfg.includeToolContent && rawArgs ? cut(rawArgs, MAX_TOOL_CONTENT) : undefined,
        "gen_ai.tool.call.result": cfg.includeToolContent ? cut(rawResult, MAX_TOOL_CONTENT) : undefined,
        "terma.skill.name": !isError && cfg.includeToolContent && skillName ? skillName : undefined,
        "terma.skill.source": !isError && skillName ? "tool" : undefined,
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
