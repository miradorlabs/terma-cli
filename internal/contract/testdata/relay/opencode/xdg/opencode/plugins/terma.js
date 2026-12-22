// Terma telemetry plugin for OpenCode.

const CONFIG = {"version":1,"endpoint":"http://127.0.0.1:43180","headers":{"Authorization":"Bearer relay-token"},"signals":["traces","logs","metrics"],"includePrompts":true,"includeToolContent":true,"hookCommand":["/usr/local/bin/terma","hook"]}

import { createHash } from "node:crypto"
import { existsSync, readFileSync } from "node:fs"
import { spawn, execFile } from "node:child_process"
import { dirname, isAbsolute, join, resolve } from "node:path"

const MAX_TEXT = 64 * 1024
const MAX_TOOL_CONTENT = 16 * 1024
const MAX_TOOL_TITLE = 512
const MAX_ERROR = 1024
const BATCH_SIZE = 64
const BATCH_DELAY_MS = 3000
const MAX_RETRIES = 5
const MAX_PENDING_BATCHES = 32
const MAX_PENDING_BYTES = 8 * 1024 * 1024
const HEADERS_TTL_MS = 29 * 60 * 1000
const HOOK_TIMEOUT_MS = 2000
const HOOK_KILL_GRACE_MS = 250
const NOTIFY_TIMEOUT_MS = 3000
const MAX_NOTIFY_BYTES = 64 * 1024
const MAX_COACH_ERROR = 2000
const MAX_HOOK_QUEUE = 64
const HOOK_QUEUE_WAIT_MS = 10000
const MISSING_RETRY_MS = 60 * 1000
const LOG_SETTLE_MS = 1500
const EXIT_FLUSH_MS = 4000
const EXIT_QUEUE_MS = 8000
const RECORD_WAIT_MS = 5000
const MAX_SESSIONS = 512
const MAX_PARENTS = 65536
const MAX_EVENTS = 8192
const MAX_PER_SESSION = 1024
const MAX_SMALL = 256

const SCOPE = { name: "terma-opencode", version: "2" }
const DEFAULT_HOOK = ["terma", "hook"]
const EDIT_TOOLS = new Set(["write", "edit", "apply_patch", "patch"])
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
const SKILL_TOOLS = new Set(["skill", "load_skill", "read_skill", "use_skill", "invoke_skill", "get_skill"])
const BUILTIN_UNDERSCORE_TOOLS = new Set(["apply_patch", "plan_enter", "plan_exit"])
const PLACEHOLDER_TITLE = /^New session - \d{4}-\d{2}-\d{2}T/
const RULE_REFUSAL = "The user has specified a rule which prevents"

const RE_SKILL_TAG = /^[ \t]*(?:<skills_instructions>\s*)?<skill(?:\s[^>\r\n]*)?>\s*<name>([^<\r\n]+)<\/name>/gim
const RE_SKILL_NAME_TAG = /^[ \t]*<skill-name>([^<\r\n]+)<\/skill-name>/gim
const RE_SKILL_ATTR = /^[ \t]*<(?:skill|read-skill-result)\b[^>\r\n]*\bname\s*=\s*["']([^"'\r\n]+)["']/gim
const RE_SKILL_FORMAT = /<skill-format>\s*true\s*<\/skill-format>/i
const RE_COMMAND_NAME = /^[ \t]*<command-name>([^<\r\n]+)<\/command-name>/gim
const RE_BASE_DIR_SKILL = /^[ \t]*Base directory for this skill:\s*([^\r\n]+)/gim
const RE_SLASH_SKILL = /^[ \t]*\/skill:([A-Za-z0-9][A-Za-z0-9._:/-]*)/gm
const RE_SKILL_URI = /^[ \t]*skill:\/\/([A-Za-z0-9][A-Za-z0-9._:/-]*)/gm

function byteLen(s) {
  return typeof s === "string" && s.length > 0 ? Buffer.byteLength(s, "utf8") : 0
}

function positiveInt(v) {
  return typeof v === "number" && Number.isFinite(v) && v > 0 ? Math.round(v) : 0
}

function normalizeTrigger(raw) {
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
      return ""
  }
}

function extractContextMeta(modelObj, extra) {
  const m = modelObj && typeof modelObj === "object" ? modelObj : {}
  const e = extra && typeof extra === "object" ? extra : {}
  const window =
    positiveInt(m.limit?.context) ||
    positiveInt(m.contextWindow) ||
    positiveInt(m.context_window) ||
    positiveInt(e.contextWindow) ||
    positiveInt(e.context_window) ||
    positiveInt(e.model_context_window)
  const threshold =
    positiveInt(m.limit?.compaction) ||
    positiveInt(m.compactionThreshold) ||
    positiveInt(m.compaction_threshold) ||
    positiveInt(e.compactionThreshold) ||
    positiveInt(e.compaction_threshold)
  return { window, threshold }
}

function applyContextMeta(s, meta) {
  if (!s || !meta) return
  if (meta.window > 0) s.contextWindow = meta.window
  if (meta.threshold > 0) s.compactionThreshold = meta.threshold
}

function cleanSkillName(raw) {
  let s = str(raw).trim().replace(/^\/+|\/+$/g, "")
  const ws = s.search(/\s/)
  if (ws >= 0) s = s.slice(0, ws)
  if (!s || s === "." || s === ".." || s.length > 128) return ""
  return s
}

function extractSkillFromPath(p) {
  const raw = str(p).trim()
  if (!raw) return ""
  if (raw.startsWith("skill://")) {
    const rest = raw.slice("skill://".length).replace(/^\/+/, "")
    return cleanSkillName(rest.split("/")[0] || "")
  }
  const norm = raw.replace(/\\/g, "/")
  const parts = []
  for (const seg of norm.split("/")) {
    if (!seg || seg === ".") continue
    if (seg === "..") {
      if (parts.length > 0 && parts[parts.length - 1] !== "..") parts.pop()
      else if (!norm.startsWith("/")) parts.push("..")
      continue
    }
    parts.push(seg)
  }
  if (parts.length < 3) return ""
  const last = parts[parts.length - 1].toLowerCase()
  if (last === "skill.md") {
    const isSkills = (seg) => seg !== undefined && (seg.toLowerCase() === "skills" || seg.toLowerCase() === ".skills")
    const parent = parts[parts.length - 3]
    const grandparent = parts.length >= 4 ? parts[parts.length - 4] : undefined
    if (!isSkills(parent) && !isSkills(grandparent)) return ""
    return cleanSkillName(parts[parts.length - 2])
  }
  return ""
}

function extractToolSkill(toolName, input, files) {
  const lower = str(toolName).trim().toLowerCase()
  if (SKILL_TOOLS.has(lower)) {
    if (input && typeof input === "object") {
      for (const k of ["skill", "skill_name", "skillName", "name", "id"]) {
        const direct = cleanSkillName(input[k])
        if (direct) return direct
      }
      for (const k of ["path", "file_path", "filePath", "uri"]) {
        const fromPath = extractSkillFromPath(input[k])
        if (fromPath) return fromPath
      }
    }
    return ""
  }
  if (FILE_READ_TOOLS.has(lower)) {
    if (input && typeof input === "object") {
      for (const k of ["file_path", "filePath", "AbsolutePath", "absolute_path", "path", "target_file"]) {
        const fromInput = extractSkillFromPath(input[k])
        if (fromInput) return fromInput
      }
    }
    for (const f of files ?? []) {
      const fromFile = extractSkillFromPath(f)
      if (fromFile) return fromFile
    }
  }
  return ""
}

function extractPromptSkills(text) {
  const s = str(text)
  if (!s) return []
  const seen = new Set()
  const out = []
  const add = (v) => {
    const sk = cleanSkillName(v)
    if (sk && !seen.has(sk)) {
      seen.add(sk)
      out.push(sk)
    }
  }
  for (const m of s.matchAll(RE_SKILL_TAG)) add(m[1])
  for (const m of s.matchAll(RE_SKILL_NAME_TAG)) add(m[1])
  for (const m of s.matchAll(RE_SKILL_ATTR)) add(m[1])
  if (RE_SKILL_FORMAT.test(s)) {
    for (const m of s.matchAll(RE_COMMAND_NAME)) add(m[1])
    for (const m of s.matchAll(RE_BASE_DIR_SKILL)) {
      const parts = m[1].trim().replace(/\\/g, "/").split("/").filter(Boolean)
      if (parts.length > 0) add(parts[parts.length - 1])
    }
  }
  for (const m of s.matchAll(RE_SLASH_SKILL)) add(m[1])
  for (const m of s.matchAll(RE_SKILL_URI)) add(extractSkillFromPath("skill://" + m[1]))
  return out
}

function isAuxiliaryCall(c) {
  return c.kind === "title" || c.kind === "compaction" || c.agent === "title" || c.agent === "compaction"
}

function emptyBytes() {
  return { system: 0, tools: 0, files: 0, summary: 0, messages: 0 }
}

const KEY = Symbol.for("terma.opencode.state/2")
const state = (globalThis[KEY] ??= newState())

const loggers = []

function newState() {
  return {
    config: settings(null),
    exporter: {
      spans: [],
      records: [],
      timer: null,
      batches: [],
      pendingBytes: 0,
      draining: false,
      inflight: Promise.resolve(),
      dropped: 0,
      droppedWarned: false,
      headers: null,
      headersAt: 0,
    },
    hooks: {
      missing: false,
      missingAt: 0,
      warned: false,
      running: new Set(),
      unowned: { hookQueue: Promise.resolve(), hookPending: 0 },
    },
    sessions: new Map(),
    dark: new Set(),
    parents: new Map(),
    seenEvents: new Set(),
    owners: 0,
  }
}

function settings(raw) {
  const c = raw && typeof raw === "object" ? raw : {}
  const strings = (v) => (Array.isArray(v) ? v.filter((x) => typeof x === "string") : [])
  const hookCommand = strings(c.hookCommand)
  const resourceAttributes = {}
  for (const [k, v] of Object.entries(c.resourceAttributes ?? {})) {
    if (k && typeof v === "string" && v) resourceAttributes[k] = v
  }
  return {
    endpoint: typeof c.endpoint === "string" ? c.endpoint.replace(/\/+$/, "") : "",
    headers: c.headers && typeof c.headers === "object" ? { ...c.headers } : {},
    headersHelper: typeof c.headersHelper === "string" ? c.headersHelper : "",
    signals: strings(c.signals),
    includePrompts: c.includePrompts === true,
    includeToolContent: c.includeToolContent === true,
    resourceAttributes,
    hookCommand: hookCommand.length > 0 && hookCommand.length === c.hookCommand.length ? hookCommand : DEFAULT_HOOK,
  }
}

function configure(st, raw) {
  const next = settings(raw)
  const route = (c) => JSON.stringify([c.endpoint, c.headers, c.headersHelper, c.hookCommand])
  if (route(st.config) !== route(next)) {
    flush()
    st.exporter.headers = null
    st.exporter.headersAt = 0
    st.hooks.missing = false
    st.hooks.missingAt = 0
    st.hooks.warned = false
    st.exporter.droppedWarned = false
  }
  st.config = next
}

function remember(coll, key, value, max = MAX_PER_SESSION) {
  if (coll instanceof Map) {
    coll.delete(key)
    coll.set(key, value)
  } else {
    coll.add(key)
  }
  while (coll.size > max) coll.delete(coll.keys().next().value)
}

function fresh(event) {
  const id = event?.id
  if (typeof id !== "string" || !id) return true
  if (state.seenEvents.has(id)) return false
  remember(state.seenEvents, id, undefined, MAX_EVENTS)
  return true
}

function sleep(ms, unref = false) {
  return new Promise((r) => {
    const t = setTimeout(r, ms)
    if (unref) t.unref?.()
  })
}

function sha(s) {
  return createHash("sha256").update(s).digest("hex")
}
function traceId(sessionID) {
  return sha("terma-opencode:" + sessionID).slice(0, 32)
}
function spanId(kind, id) {
  return sha("terma-opencode-span:" + kind + ":" + id).slice(0, 16)
}
function qualify(messageID, callID) {
  return String(messageID ?? "") + ":" + String(callID ?? "")
}
function nanos(ms) {
  return (BigInt(Math.round(Number.isFinite(ms) ? ms : Date.now())) * 1000000n).toString()
}
function num(v) {
  return typeof v === "number" && Number.isFinite(v) ? v : undefined
}
function str(v) {
  return typeof v === "string" ? v : ""
}
function truncate(s, max) {
  if (typeof s !== "string") return ""
  return s.length > max ? s.slice(0, max) + "…" : s
}

function attr(key, value) {
  if (value === undefined || value === null || value === "") return null
  switch (typeof value) {
    case "string":
      return { key, value: { stringValue: value } }
    case "boolean":
      return { key, value: { boolValue: value } }
    case "number":
      if (!Number.isFinite(value)) return null
      return Number.isInteger(value) ? { key, value: { intValue: String(value) } } : { key, value: { doubleValue: value } }
    case "object": {
      if (!Array.isArray(value)) return null
      const values = value.filter((v) => typeof v === "string").map((v) => ({ stringValue: v }))
      return values.length > 0 ? { key, value: { arrayValue: { values } } } : null
    }
    default:
      return null
  }
}
function attrs(obj) {
  const out = []
  for (const [k, v] of Object.entries(obj)) {
    const a = attr(k, v)
    if (a) out.push(a)
  }
  return out
}

function exportItem(kind, item) {
  const ex = state.exporter
  ex[kind].push(item)
  if (ex.spans.length + ex.records.length >= BATCH_SIZE) {
    flush()
    return
  }
  if (ex.timer) return
  ex.timer = setTimeout(flush, BATCH_DELAY_MS)
  ex.timer.unref?.()
}

function flush() {
  const ex = state.exporter
  if (ex.timer) {
    clearTimeout(ex.timer)
    ex.timer = null
  }
  const spans = ex.spans
  const records = ex.records
  ex.spans = []
  ex.records = []
  if (spans.length === 0 && records.length === 0) return ex.inflight
  const cfg = state.config
  const resource = { attributes: attrs({ "service.name": "opencode", ...cfg.resourceAttributes }) }
  const sends = []
  if (spans.length > 0) sends.push(["/v1/traces", JSON.stringify({ resourceSpans: [{ resource, scopeSpans: [{ scope: SCOPE, spans }] }] })])
  if (records.length > 0) sends.push(["/v1/logs", JSON.stringify({ resourceLogs: [{ resource, scopeLogs: [{ scope: SCOPE, logRecords: records }] }] })])
  const bytes = sends.reduce((n, [, payload]) => n + Buffer.byteLength(payload), 0)
  ex.batches.push({ cfg, sends, items: spans.length + records.length, bytes })
  ex.pendingBytes += bytes
  while (ex.batches.length > MAX_PENDING_BATCHES || (ex.pendingBytes > MAX_PENDING_BYTES && ex.batches.length > 1)) {
    const old = ex.batches.shift()
    ex.pendingBytes -= old.bytes
    ex.dropped += old.items
    if (!ex.droppedWarned) {
      ex.droppedWarned = true
      const log = loggers[loggers.length - 1]
      try {
        log?.("terma: the relay is not answering; some OpenCode telemetry was dropped.")
      } catch {}
    }
  }
  if (!ex.draining) {
    ex.draining = true
    ex.inflight = drain(ex)
  }
  return ex.inflight
}

async function drain(ex) {
  try {
    while (ex.batches.length > 0) {
      const { cfg, sends, bytes } = ex.batches.shift()
      ex.pendingBytes -= bytes
      try {
        for (const [path, payload] of sends) await post(cfg, path, payload)
      } catch {}
    }
  } finally {
    ex.draining = false
  }
}

async function post(cfg, path, payload) {
  if (!cfg.endpoint) return
  for (let attempt = 0; attempt <= MAX_RETRIES; attempt++) {
    try {
      const auth = await authHeaders(cfg)
      const res = await fetch(cfg.endpoint + path, {
        method: "POST",
        headers: { "content-type": "application/json", ...auth },
        body: payload,
      })
      await res.arrayBuffer().catch(() => {})
      if (res.ok) return
      if (res.status === 401 || res.status === 403) {
        if (state.config === cfg) state.exporter.headers = null
        return
      }
      if (res.status < 500 && res.status !== 429) return
    } catch {
    }
    if (attempt < MAX_RETRIES) await sleep(Math.min(30000, 1000 * 2 ** attempt))
  }
}

async function authHeaders(cfg) {
  const ex = state.exporter
  const current = state.config === cfg
  if (current && ex.headers && Date.now() - ex.headersAt < HEADERS_TTL_MS) return ex.headers
  let headers = {}
  if (cfg.headersHelper) {
    try {
      const out = await new Promise((ok, fail) => {
        execFile(cfg.headersHelper, [], { timeout: 5000, maxBuffer: 64 * 1024, windowsHide: true }, (err, stdout) => (err ? fail(err) : ok(stdout)))
      })
      const parsed = JSON.parse(out)
      if (parsed && typeof parsed === "object") headers = parsed
    } catch {
      headers = {}
    }
  } else {
    headers = { ...cfg.headers }
  }
  if (current) {
    ex.headers = headers
    ex.headersAt = Date.now()
  }
  return headers
}

function runHook(lane, event, payload) {
  const h = state.hooks
  if (termaMissing() || lane.hookPending >= MAX_HOOK_QUEUE) return Promise.resolve(false)
  const argv = state.config.hookCommand
  let done
  const answer = new Promise((r) => {
    done = r
  })
  let settled = false
  let running
  const settle = (ok) => {
    if (!settled) {
      settled = true
      clearTimeout(queued)
      clearTimeout(running)
      done(ok)
    }
  }
  const giveUp = (ms) => {
    const t = setTimeout(() => settle(false), ms)
    t.unref?.()
    return t
  }
  const queued = giveUp(HOOK_QUEUE_WAIT_MS)
  lane.hookPending++
  h.running.add(lane)
  const slot = lane.hookQueue.then(() => {
    clearTimeout(queued)
    if (!settled) running = giveUp(HOOK_TIMEOUT_MS + HOOK_KILL_GRACE_MS + 500)
    return spawnHook(argv, event, payload)
  })
  lane.hookQueue = slot.then((s) => s.exit, () => undefined).finally(() => {
    if (--lane.hookPending <= 0) h.running.delete(lane)
  })
  slot.then((s) => s.result, () => false).then(settle, () => settle(false))
  return answer
}

function hookText(event, payload) {
  if (termaMissing()) return Promise.resolve("")
  const argv = state.config.hookCommand
  return new Promise((done) => {
    let out = ""
    let settled = false
    let child = null
    const finish = (text) => {
      if (!settled) {
        settled = true
        clearTimeout(timer)
        done(text)
      }
    }
    const grouped = process.platform !== "win32"
    const timer = setTimeout(() => {
      try {
        if (grouped && child?.pid > 1) process.kill(-child.pid, "SIGKILL")
        else child?.kill("SIGKILL")
      } catch {}
      finish("")
    }, NOTIFY_TIMEOUT_MS)
    timer.unref?.()
    try {
      child = spawn(argv[0], [...argv.slice(1), event], { stdio: ["pipe", "pipe", "ignore"], detached: grouped, windowsHide: true })
      child.on("spawn", termaFound)
      child.on("error", (err) => {
        if (err?.code === "ENOENT" || err?.code === "EACCES") termaLost(argv[0], err.code)
        finish("")
      })
      child.stdout.setEncoding("utf8")
      child.stdout.on("data", (chunk) => {
        if (out.length < MAX_NOTIFY_BYTES) out += chunk
      })
      child.on("close", (code) => finish(code === 0 && out.length <= MAX_NOTIFY_BYTES ? out.trim() : ""))
      child.stdin.on("error", () => {})
      child.stdin.end(JSON.stringify(payload))
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "EACCES") termaLost(argv[0], err.code)
      finish("")
    }
  })
}

function notePart(sessionID, messageID, text) {
  return { id: "prt_terma" + Date.now().toString(36) + Math.random().toString(36).slice(2, 10), type: "text", text, synthetic: true, sessionID, messageID }
}

function spawnHook(argv, event, payload) {
  if (termaMissing()) return { result: Promise.resolve(false), exit: Promise.resolve() }
  const grouped = process.platform !== "win32"
  let resolveExit
  const exit = new Promise((r) => {
    resolveExit = r
  })
  const result = new Promise((done) => {
    let settled = false
    let exited = false
    let child = null
    let killTimer
    const finish = (ok) => {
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
    const sendKill = (sig) => {
      try {
        if (grouped && child.pid > 1) return void process.kill(-child.pid, sig)
      } catch (err) {
        if (err?.code === "ESRCH") return markExited()
      }
      try {
        child.kill(sig)
      } catch (err) {
        if (err?.code === "ESRCH") markExited()
      }
    }
    const timer = setTimeout(() => {
      if (!child) {
        markExited()
        return finish(false)
      }
      sendKill("SIGTERM")
      killTimer = setTimeout(() => {
        sendKill("SIGKILL")
        child.unref?.()
        finish(false)
      }, HOOK_KILL_GRACE_MS)
      killTimer.unref?.()
    }, HOOK_TIMEOUT_MS)
    timer.unref?.()
    try {
      child = spawn(argv[0], [...argv.slice(1), event], { stdio: ["pipe", "ignore", "ignore"], detached: grouped, windowsHide: true })
      child.on("spawn", termaFound)
      child.on("error", (err) => {
        if (err?.code === "ENOENT" || err?.code === "EACCES") termaLost(argv[0], err.code)
        if (!child?.pid || err?.code === "ESRCH") markExited()
        finish(false)
      })
      child.on("close", (code) => {
        markExited()
        finish(code === 0)
      })
      child.stdin.on("error", () => {})
      child.stdin.end(JSON.stringify(payload))
    } catch (err) {
      if (err?.code === "ENOENT" || err?.code === "EACCES") termaLost(argv[0], err.code)
      markExited()
      finish(false)
    }
  })
  return { result, exit }
}

function termaLost(command, code) {
  const h = state.hooks
  h.missing = true
  h.missingAt = Date.now()
  if (h.warned) return
  h.warned = true
  const log = loggers[loggers.length - 1]
  try {
    log?.(`terma: cannot run ${command} (${code}). OpenCode sessions are not recorded until "terma setup" is run again.`)
  } catch {}
}

function termaFound() {
  state.hooks.missing = false
  state.hooks.missingAt = 0
}

function termaMissing() {
  const h = state.hooks
  return h.missing && Date.now() - h.missingAt < MISSING_RETRY_MS
}

function newSession(id, owner) {
  return {
    id,
    known: false,
    latest: null,
    recordArrived: null,
    first: null,
    parentID: "",
    directory: "",
    askedDirectory: "",
    movedAt: 0,
    claimedAt: 0,
    version: "",
    created: 0,
    title: "",
    sentTitle: "",
    lastTitleTime: 0,
    queue: Promise.resolve(),
    busy: 0,
    hookQueue: Promise.resolve(),
    hookPending: 0,
    claimed: false,
    dark: false,
    policy: {},
    owner,
    messages: new Map(),
    texts: new Map(),
    doneCalls: new Set(),
    doneTools: new Set(),
    coachStarts: new Map(),
    uncoached: new Map(),
    asked: new Map(),
    rejected: new Set(),
    pendingTitle: null,
    contextWindow: 0,
    compactionThreshold: 0,
    bytes: emptyBytes(),
    entry: {},
  }
}

function sight(sessionID, { record, fetch, owner } = {}) {
  if (typeof sessionID !== "string" || !sessionID) return null
  let s = state.sessions.get(sessionID)
  if (!s) {
    s = newSession(sessionID, owner)
    state.sessions.set(sessionID, s)
    prune()
    if (record) s.latest = record
    s.first = run(s, () => firstSight(s, fetch))
  } else {
    s.uncoached ??= new Map()
    s.coachStarts ??= new Map()
    state.sessions.delete(sessionID)
    state.sessions.set(sessionID, s)
    if (record) {
      if (s.known) update(s, record)
      else {
        s.latest = record
        s.recordArrived?.()
      }
    }
  }
  return s
}

function prune() {
  if (state.sessions.size <= MAX_SESSIONS) return
  for (const [id, s] of state.sessions) {
    if (s.busy === 0 && s.hookPending === 0) {
      state.sessions.delete(id)
      if (state.sessions.size <= MAX_SESSIONS) return
    }
  }
}

async function firstSight(s, lookup) {
  let rec = s.latest
  if (!rec) {
    let timer
    let fetched = null
    await new Promise((r) => {
      s.recordArrived = r
      timer = setTimeout(r, RECORD_WAIT_MS)
      Promise.resolve()
        .then(lookup)
        .then((f) => f?.id === s.id && r((fetched = f)), () => {})
    })
    clearTimeout(timer)
    s.recordArrived = null
    rec = s.latest ?? fetched
  }
  if (!rec) {
    darken(s)
    return
  }
  s.latest = null
  s.known = true
  adopt(s, str(rec.parentID))
  s.directory = str(rec.directory)
  s.askedDirectory = s.directory
  s.version = str(rec.version)
  s.created = num(rec.created) ?? 0
  const titled = (s.title = str(rec.title))
  const titleSeenAt = Date.now()
  s.policy = repoPolicy(s.directory)
  s.claimed = await runHook(s, "opencode-session-start", base(s))
  s.claimedAt = Date.now()
  if (!s.claimed && termaMissing()) {
    darken(s)
    return
  }
  if (!s.parentID && isRealTitle(titled)) {
    s.sentTitle = titled
    emitTitle(s, titled, titleSeenAt)
  }
}

function adopt(s, parentID) {
  s.parentID = parentID
  if (parentID && parentID !== s.id) remember(state.parents, s.id, parentID, MAX_PARENTS)
}

function update(s, rec) {
  if (rec.directory && rec.directory !== (s.askedDirectory || s.directory)) {
    const directory = rec.directory
    s.askedDirectory = directory
    run(s, async () => {
      s.directory = directory
      s.policy = repoPolicy(directory)
      if (!(await runHook(s, "opencode-prompt", base(s)))) {
        darken(s)
        return
      }
      s.movedAt = Date.now() + 1
    })
  }
  if (rec.parentID) adopt(s, rec.parentID)
  if (rec.title && rec.title !== s.title) {
    s.title = rec.title
    const time = Date.now()
    run(s, () => title(s, { title: rec.title, time }))
  }
}

function run(s, fn) {
  if (!s) return Promise.resolve()
  s.busy++
  s.queue = s.queue.then(async () => {
    try {
      if (!blocked(s)) await fn()
    } catch {
    } finally {
      s.busy--
    }
  })
  return s.queue
}

function blocked(s) {
  if (!s.claimed && termaMissing()) darken(s)
  return s.dark || isDark(s)
}

function darken(s) {
  s.dark = true
  state.dark.add(s.id)
}

function isDark(s) {
  let id = s.id
  for (let i = 0; i < 16 && id; i++) {
    if (state.dark.has(id)) return true
    id = state.parents.get(id)
  }
  return false
}

function repoPolicy(directory) {
  if (!directory) return {}
  let root = directory
  for (let d = directory, i = 0; d && i < 64; i++) {
    if (existsSync(join(d, ".git"))) {
      root = d
      break
    }
    const parent = dirname(d)
    if (parent === d) break
    d = parent
  }
  try {
    const local = JSON.parse(readFileSync(join(root, ".opencode", "terma.json"), "utf8"))
    const out = {}
    if (Array.isArray(local.signals)) out.signals = local.signals.filter((x) => typeof x === "string")
    if (typeof local.includePrompts === "boolean") out.includePrompts = local.includePrompts
    if (typeof local.includeToolContent === "boolean") out.includeToolContent = local.includeToolContent
    return out
  } catch {
    return {}
  }
}

function policyOf(s, policy = s.policy) {
  const c = state.config
  const p = policy ?? {}
  return {
    signals: p.signals ?? c.signals,
    includePrompts: p.includePrompts ?? c.includePrompts,
    includeToolContent: p.includeToolContent ?? c.includeToolContent,
  }
}

function isRealTitle(t) {
  return typeof t === "string" && t.trim() !== "" && !PLACEHOLDER_TITLE.test(t)
}

function base(s) {
  return { session_id: s.id, cwd: s.directory, parent_session_id: s.parentID || undefined }
}

function coachable(s, begun) {
  return !begun || begun.directory === s.directory
}

function common(s) {
  const out = {
    "session.id": s.id,
    "opencode.version": s.version,
    "opencode.parent_session.id": s.parentID || undefined,
  }
  if (s.parentID) {
    out["terma.agent.id"] = s.id
    out["terma.agent.parent.id"] = s.parentID
    out["terma.agent.is_subagent"] = true
  }
  return out
}

function emitSpan(s, span, policy) {
  if (!state.config.endpoint || !policyOf(s, policy).signals.includes("traces")) return
  exportItem("spans", { traceId: traceId(s.id), ...span })
}

function emitRecord(s, name, body, extra, time, policy) {
  if (!state.config.endpoint || !policyOf(s, policy).signals.includes("logs")) return
  exportItem("records", {
    timeUnixNano: nanos(time),
    severityNumber: 9,
    severityText: "INFO",
    body: { stringValue: body ?? "" },
    attributes: attrs({ "event.name": name, ...extra, ...common(s) }),
    traceId: traceId(s.id),
  })
}

function attachCategoryBytes(a, bytes) {
  if (!bytes) return
  if (!(bytes.system > 0 || bytes.tools > 0 || bytes.files > 0 || bytes.summary > 0 || bytes.messages > 0)) return
  a["terma.context.breakdown.system_bytes"] = Math.max(0, bytes.system || 0)
  a["terma.context.breakdown.tools_bytes"] = Math.max(0, bytes.tools || 0)
  a["terma.context.breakdown.files_bytes"] = Math.max(0, bytes.files || 0)
  a["terma.context.breakdown.summary_bytes"] = Math.max(0, bytes.summary || 0)
  a["terma.context.breakdown.messages_bytes"] = Math.max(0, bytes.messages || 0)
}

function call(s, c) {
  const p = policyOf(s)
  const auxiliary = isAuxiliaryCall(c)
  if (!auxiliary) {
    applyContextMeta(s, { window: positiveInt(c.contextWindow), threshold: positiveInt(c.compactionThreshold) })
  }
  const a = {
    "gen_ai.operation.name": "chat",
    "opencode.call.id": c.id,
    "opencode.call.kind": c.kind,
    "opencode.message.id": c.messageID,
    "opencode.parent_message.id": c.kind ? undefined : c.turn,
    "gen_ai.request.model": c.model,
    "gen_ai.provider.name": c.provider,
    "opencode.agent": c.agent,
    "gen_ai.agent.name": s.parentID && c.agent ? c.agent : undefined,
    "terma.agent.type": s.parentID ? (c.agent || "subagent") : undefined,
    "opencode.compaction.reason": c.compactionReason,
    "terma.model_call.category": auxiliary ? "auxiliary" : undefined,
    "terma.context.window_size": auxiliary ? (positiveInt(c.contextWindow) || undefined) : (positiveInt(c.contextWindow) || s.contextWindow || undefined),
    "terma.compaction.threshold": auxiliary ? (positiveInt(c.compactionThreshold) || undefined) : (positiveInt(c.compactionThreshold) || s.compactionThreshold || undefined),
  }
  const used = c.error ? (v) => (num(v) > 0 ? v : undefined) : num
  const t = c.tokens ?? {}
  a["gen_ai.usage.input_tokens"] = used(t.input)
  a["gen_ai.usage.output_tokens"] = used(t.output)
  a["opencode.usage.reasoning_tokens"] = used(t.reasoning)
  a["gen_ai.usage.cache_read.input_tokens"] = used(t.cacheRead)
  a["gen_ai.usage.cache_write.input_tokens"] = used(t.cacheWrite)
  a["gen_ai.usage.total_cost"] = used(c.cost)
  if (c.error) {
    a["error.type"] = c.error.type
    if (p.includePrompts && p.includeToolContent) a["opencode.error.message"] = truncate(str(c.error.message), MAX_ERROR)
  } else {
    a["gen_ai.response.finish_reasons"] = typeof c.finish === "string" ? c.finish : undefined
    const text = str(c.text)
    if (text) {
      a["opencode.completion.length"] = text.length
      if (p.includePrompts) a["gen_ai.completion"] = truncate(text, MAX_TEXT)
    }
    if (!auxiliary) s.bytes.messages += byteLen(text)
  }
  if (!auxiliary) attachCategoryBytes(a, s.bytes)
  emitSpan(s, {
    spanId: spanId("call", c.id),
    name: "chat " + str(c.model),
    kind: 3,
    startTimeUnixNano: nanos(c.start),
    endTimeUnixNano: nanos(c.end),
    attributes: attrs({ ...a, ...common(s) }),
    status: c.error ? { code: 2 } : { code: 1 },
  })
  if (c.kind === "compaction" && !c.error) {
    s.bytes = { ...emptyBytes(), system: s.bytes.system || 0, summary: byteLen(str(c.text)) }
    const compAttrs = {
      "gen_ai.main_agent.name": "opencode",
      "gen_ai.conversation.compacted": true,
      "terma.evidence.source": "opencode_plugin",
      "terma.compaction.item.id": c.id || c.messageID || ("compaction-" + String(c.end ?? c.start ?? Date.now())),
      "terma.compaction.trigger": normalizeTrigger(c.compactionReason) || undefined,
      "terma.compaction.pre_tokens": positiveInt(c.preTokens) || undefined,
      "terma.compaction.post_tokens": positiveInt(c.postTokens) || undefined,
      "terma.context.window_size": positiveInt(c.contextWindow) || s.contextWindow || undefined,
      "terma.compaction.threshold": positiveInt(c.compactionThreshold) || s.compactionThreshold || undefined,
      "gen_ai.request.model": c.model,
      "gen_ai.agent.name": s.parentID && c.agent ? c.agent : undefined,
      "terma.agent.type": s.parentID ? (c.agent || "subagent") : undefined,
      "terma.operation.duration_ms": num(c.start) !== undefined && num(c.end) !== undefined && c.end >= c.start ? Math.round(c.end - c.start) : undefined,
    }
    emitRecord(s, "terma.compaction", "", compAttrs, c.end ?? c.start)
  }
}

function tool(s, t) {
  const p = policyOf(s, t.policy)
  const id = qualify(t.messageID, t.callID)
  const kept = s.uncoached.get(t.callID)
  s.uncoached.delete(t.callID)
  const output = t.status === "completed" && kept !== undefined ? kept : str(t.output)
  const files = Array.isArray(t.files) ? t.files.filter((f) => typeof f === "string" && f) : []
  const rawInput = t.input === undefined ? "" : JSON.stringify(t.input)
  if (FILE_READ_TOOLS.has(str(t.name).toLowerCase())) {
    s.bytes.files += byteLen(output)
    s.bytes.tools += byteLen(rawInput)
  } else {
    s.bytes.tools += byteLen(rawInput) + byteLen(output)
  }
  const skillName = t.status === "completed" ? extractToolSkill(t.name, t.input, files) : ""
  const a = {
    "gen_ai.operation.name": "execute_tool",
    "gen_ai.tool.name": t.name,
    "gen_ai.tool.call.id": id,
    "opencode.parent_message.id": t.turn,
    "opencode.tool.status": t.status,
    "opencode.tool.denial": t.status === "denied" ? t.denial : undefined,
    "opencode.tool.exit_code": Number.isInteger(t.exitCode) ? t.exitCode : undefined,
    "opencode.tool.output_bytes": output.length,
    "opencode.mcp.server": t.mcp?.server,
    "opencode.mcp.tool": t.mcp?.tool,
    "opencode.tool.subagent_session.id": t.subagentSession,
    "terma.agent.type": s.parentID ? "subagent" : undefined,
    "terma.skill.name": p.includeToolContent && skillName ? skillName : undefined,
    "terma.skill.source": skillName ? "tool" : undefined,
  }
  if (p.includeToolContent) {
    a["gen_ai.tool.call.arguments"] = t.input === undefined ? undefined : truncate(rawInput, MAX_TOOL_CONTENT)
    a["gen_ai.tool.call.result"] = truncate(output, MAX_TOOL_CONTENT)
    a["opencode.tool.files"] = files
    a["opencode.tool.title"] = truncate(str(t.title), MAX_TOOL_TITLE)
  }
  emitSpan(s, {
    spanId: spanId("tool", id),
    name: "execute_tool " + str(t.name),
    kind: 1,
    startTimeUnixNano: nanos(t.start),
    endTimeUnixNano: nanos(t.end),
    attributes: attrs({ ...a, ...common(s) }),
    status: t.status === "completed" ? { code: 1 } : { code: 2 },
  }, t.policy)
  if (skillName) {
    emitRecord(s, "terma.skill.loaded", "", {
      "gen_ai.main_agent.name": "opencode",
      "terma.evidence.source": "opencode_plugin",
      "terma.skill.name": p.includeToolContent ? skillName : undefined,
      "terma.skill.source": "tool",
      "terma.skill.trigger": s.parentID ? "nested" : "model",
      "terma.agent.type": s.parentID ? "subagent" : undefined,
      "terma.turn.id": t.turn,
      "gen_ai.tool.call.id": id,
      "gen_ai.tool.name": t.name,
    }, t.end ?? t.start, t.policy)
  }
  if (EDIT_TOOLS.has(t.name) && t.status === "completed" && files.length > 0) {
    runHook(s, "opencode-file-edit", { ...base(s), tool: t.name, tool_call_id: id, files })
  }
}

function prompt(s, pr) {
  const text = str(pr.text)
  const includePrompts = policyOf(s).includePrompts
  s.bytes.messages += byteLen(text)
  const floor = Math.max(s.claimedAt ?? 0, s.movedAt)
  const time = floor ? Math.max(num(pr.time) ?? Date.now(), floor) : pr.time
  emitRecord(s, "opencode.user_prompt", includePrompts ? truncate(text, MAX_TEXT) : "", {
    "opencode.message.id": pr.messageID,
    "opencode.prompt.length": text.length,
    "opencode.agent": pr.agent,
    "gen_ai.agent.name": s.parentID && pr.agent ? pr.agent : undefined,
    "terma.agent.type": s.parentID ? (pr.agent || "subagent") : undefined,
    "gen_ai.request.model": pr.model,
    "gen_ai.provider.name": pr.provider,
  }, time)
  for (const skillName of extractPromptSkills(text)) {
    emitRecord(s, "terma.skill.loaded", "", {
      "gen_ai.main_agent.name": "opencode",
      "terma.evidence.source": "opencode_plugin",
      "terma.skill.name": includePrompts ? skillName : undefined,
      "terma.skill.source": "prompt",
      "terma.skill.trigger": s.parentID ? "nested" : "user",
      "terma.turn.id": pr.messageID,
      "gen_ai.agent.name": s.parentID && pr.agent ? pr.agent : undefined,
      "terma.agent.type": s.parentID ? (pr.agent || "subagent") : undefined,
    }, time)
  }
  runHook(s, "opencode-prompt", base(s))
}

function title(s, t) {
  if (s.parentID || !isRealTitle(t.title) || t.title === s.sentTitle) return
  s.sentTitle = t.title
  emitTitle(s, t.title, t.time)
}

function emitTitle(s, text, time) {
  const at = Math.max(num(time) ?? Date.now(), s.lastTitleTime + 1, s.movedAt)
  s.lastTitleTime = at
  emitRecord(s, "opencode.session.title", policyOf(s).includePrompts ? text : "", {}, at)
}

function titleCallStarted(s, c) {
  if (s.pendingTitle) titleCallEnded(s, { end: num(c.start) ?? Date.now() })
  s.pendingTitle = { ...c }
}

function titleCallEnded(s, { end, tokens, cost } = {}) {
  const c = s.pendingTitle
  if (!c) return
  s.pendingTitle = null
  call(s, { ...c, kind: "title", end: num(end) ?? Date.now(), tokens, cost })
}

function idle(s) {
  runHook(s, "opencode-idle", base(s))
}

function end(s, reason) {
  if (s.pendingTitle) titleCallEnded(s, { end: Date.now() })
  runHook(s, "opencode-session-end", { session_id: s.id, cwd: s.directory, reason })
  if (state.sessions.get(s.id) === s) state.sessions.delete(s.id)
}

function endUnknown(rec, reason) {
  if (isDark(rec)) return
  runHook(state.hooks.unowned, "opencode-session-end", { session_id: rec.id, cwd: rec.directory, reason })
}

async function shutdown(owner) {
  const now = Date.now()
  for (const s of state.sessions.values()) {
    if (s.owner === owner) run(s, () => s.pendingTitle && titleCallEnded(s, { end: now }))
  }
  const queues = async () => {
    for (let i = 0; i < 32; i++) {
      const busy = [...state.sessions.values()].filter((s) => s.owner === owner && s.busy > 0)
      if (busy.length === 0) break
      await Promise.all(busy.map((s) => s.queue))
    }
  }
  await Promise.race([queues(), sleep(EXIT_QUEUE_MS, true)])
  const hooks = [...state.hooks.running].map((lane) => lane.hookQueue)
  await Promise.race([Promise.all(hooks), sleep(HOOK_TIMEOUT_MS + HOOK_KILL_GRACE_MS, true)])
  await Promise.race([flush(), sleep(EXIT_FLUSH_MS, true)])
}

function recordOf(info) {
  if (!info || typeof info !== "object" || typeof info.id !== "string" || !info.id) return null
  return {
    id: info.id,
    parentID: str(info.parentID),
    directory: str(info.directory),
    version: str(info.version),
    created: num(info.time?.created) ?? 0,
    title: str(info.title),
  }
}

function filesOf1(s, name, st) {
  let list = []
  if (name === "read" || name === "write" || name === "edit") list = [st.input?.filePath]
  else if (name === "apply_patch" && Array.isArray(st.metadata?.files)) list = st.metadata.files.flatMap((f) => [f?.filePath, f?.movePath])
  const files = list
    .filter((f) => typeof f === "string" && f)
    .map((f) => (isAbsolute(f) || !s.directory ? f : resolve(s.directory, f)))
  return [...new Set(files)]
}

function mcpOf1(name, servers) {
  if (BUILTIN_UNDERSCORE_TOOLS.has(name)) return undefined
  let best = null
  for (const server of servers) {
    const forms = [server, server.replace(/[^A-Za-z0-9_-]/g, "_"), server.replace(/[^A-Za-z0-9]/g, "_")]
    forms.forEach((prefix, rank) => {
      if (name.length <= prefix.length + 1 || !name.startsWith(prefix + "_")) return
      if (!best || prefix.length > best.prefix.length || (prefix.length === best.prefix.length && rank < best.rank)) {
        best = { prefix, server, rank }
      }
    })
  }
  return best ? { server: best.server, tool: name.slice(best.prefix.length + 1) } : undefined
}

function entry1(s) {
  const e = s.entry
  if (!e.steps) {
    e.steps = new Set()
    e.prompts = new Set()
    e.lastPrompt = ""
    e.subagents = new Map()
    e.compactions = new Map()
  }
  e.coachTurns ??= new Map()
  return e
}

function turnOf1(s, parentID) {
  const e = entry1(s)
  if (!parentID || e.prompts.has(parentID)) return parentID || undefined
  return e.lastPrompt || parentID
}

function onAssistant1(s, info) {
  let m = s.messages.get(info.id)
  if (!m) {
    const created = num(info.time?.created)
    m = { parentID: str(info.parentID), created, copied: created !== undefined && created < s.created }
    remember(s.messages, info.id, m)
  }
  if (m.copied || s.doneCalls.has(info.id)) return
  if (!num(info.time?.completed) && !info.error) return
  remember(s.doneCalls, info.id)
  const parts = s.texts.get(info.id)
  s.texts.delete(info.id)
  const { steps, compactions } = entry1(s)
  const stepped = steps.has(info.id)
  steps.delete(info.id)
  const t = info.tokens ?? {}
  const usage = [info.cost, t.input, t.output, t.reasoning, t.cache?.read, t.cache?.write]
  if (!info.error && !stepped && !usage.some((v) => num(v) > 0)) return
  const text = parts ? [...parts.values()].filter((t) => t).join("\n\n") : ""
  const tokens = info.tokens && typeof info.tokens === "object" ? info.tokens : null
  const compaction = info.summary === true
  const compMeta = compaction ? compactions.get(m.parentID) ?? compactions.get(info.id) : undefined
  if (compaction) {
    compactions.delete(m.parentID)
    compactions.delete(info.id)
  }
  const ctxMeta = extractContextMeta(info.model, info)
  call(s, {
    id: info.id,
    kind: compaction ? "compaction" : undefined,
    messageID: info.id,
    turn: turnOf1(s, m.parentID),
    model: str(info.modelID),
    provider: str(info.providerID),
    agent: info.mode ?? info.agent,
    compactionReason: compaction ? compMeta?.reason : undefined,
    preTokens: compaction ? compMeta?.preTokens || positiveInt(info.preTokens ?? info.pre_tokens ?? info.tokensBefore ?? info.tokens_before) : 0,
    postTokens: compaction ? compMeta?.postTokens || positiveInt(info.postTokens ?? info.post_tokens ?? info.tokensAfter ?? info.tokens_after) : 0,
    contextWindow: ctxMeta.window,
    compactionThreshold: ctxMeta.threshold,
    start: num(info.time?.created),
    end: num(info.time?.completed) ?? Date.now(),
    tokens: tokens && {
      input: tokens.input,
      output: tokens.output,
      reasoning: tokens.reasoning,
      cacheRead: tokens.cache?.read,
      cacheWrite: tokens.cache?.write,
    },
    cost: info.cost,
    finish: info.finish,
    text,
    error: info.error ? { type: info.error.name, message: info.error.data?.message ?? info.error.name } : undefined,
  })
}

function keepText1(s, part) {
  let parts = s.texts.get(part.messageID)
  if (!parts) {
    parts = new Map()
    remember(s.texts, part.messageID, parts, MAX_SMALL)
  }
  if (!parts.has(part.id) && parts.size >= MAX_SMALL) return
  parts.set(part.id, str(part.text))
}

function onToolPart1(s, part, servers) {
  const st = part.state ?? {}
  const id = qualify(part.messageID, part.callID)
  const { subagents, coachTurns } = entry1(s)
  const turn = turnOf1(s, s.messages.get(part.messageID)?.parentID)
  let begun
  if (st.status === "pending" || st.status === "running") {
    remember(coachTurns, part.callID, { messageID: part.messageID, turn }, MAX_SMALL)
  } else {
    if (coachTurns.get(part.callID)?.messageID === part.messageID) coachTurns.delete(part.callID)
    begun = s.coachStarts.get(part.callID)
    if (begun?.messageID && begun.messageID !== part.messageID) begun = undefined
    if (begun) s.coachStarts.delete(part.callID)
  }
  if (part.tool === "task" && typeof st.metadata?.sessionId === "string") remember(subagents, id, st.metadata.sessionId, MAX_SMALL)
  if (st.status !== "completed" && st.status !== "error") return
  const subagent = subagents.get(id)
  subagents.delete(id)
  if (s.doneTools.has(id)) return
  remember(s.doneTools, id)
  if (st.time?.compacted) return
  if (s.messages.get(part.messageID)?.copied) return
  if (num(st.time?.end) !== undefined && st.time.end < s.created) return
  let status = "completed"
  let denial
  if (st.status === "error") {
    if (s.rejected.has(id)) {
      status = "denied"
      denial = "ask"
    } else if (str(st.error).startsWith(RULE_REFUSAL)) {
      status = "denied"
      denial = "rule"
    } else {
      status = "error"
    }
  }
  if (status === "error" && !s.parentID && coachable(s, begun)) {
    const payload = { ...base(s), observe_only: true, tool: str(part.tool), call_id: id, args: st.input, failed: true, error: truncate(str(st.error), MAX_COACH_ERROR) }
    run(s, () => hookText("opencode-tool", payload))
  }
  tool(s, {
    messageID: part.messageID,
    callID: part.callID,
    name: part.tool,
    turn,
    start: num(st.time?.start),
    end: num(st.time?.end),
    status,
    denial,
    exitCode: num(st.metadata?.exit),
    input: st.input,
    output: st.status === "completed" ? st.output : st.error,
    title: st.title,
    files: filesOf1(s, part.tool, st),
    mcp: mcpOf1(str(part.tool), servers),
    subagentSession: subagent,
  })
}

async function server(input) {
  if (!CONFIG || typeof CONFIG.endpoint !== "string" || !CONFIG.endpoint) return {}
  const owner = "opencode1:" + ++state.owners
  const mcpServers = new Set()
  const client = input?.client
  let warnedAt = 0
  loggers.push((message) => {
    warnedAt = Date.now()
    const r = client?.app?.log?.({ body: { service: "terma", level: "warn", message } })
    r?.catch?.(() => {})
  })
  if (loggers.length > 8) loggers.shift()
  const lookup = typeof client?.session?.get === "function"
    ? (id) => async () => recordOf((await client.session.get({ path: { id } }))?.data)
    : () => null
  const see = (id, record) => sight(id, { record, fetch: lookup(id), owner })
  const guard = (fn) => async (...args) => {
    try {
      await fn(...args)
    } catch {
    }
  }

  async function coachIdle(s) {
    if (!s || s.parentID || blocked(s) || typeof client?.session?.messages !== "function") return
    let reply = ""
    try {
      const list = (await client.session.messages({ path: { id: s.id } }))?.data
      const last = Array.isArray(list) ? list[list.length - 1] : undefined
      if (last?.info?.role === "assistant" && Array.isArray(last.parts)) {
        reply = last.parts.filter((x) => x?.type === "text" && x.synthetic !== true).map((x) => str(x.text)).join("\n")
      }
    } catch {
      return
    }
    await hookText("opencode-stop", { ...base(s), reply: truncate(reply, MAX_TEXT) })
  }

  function onEvent(event) {
    if (!fresh(event)) return
    const p = event?.properties ?? {}
    switch (event?.type) {
      case "session.created":
      case "session.updated": {
        const rec = recordOf(p.info)
        if (!rec) return
        const known = state.sessions.get(rec.id)
        if (known?.known && isRealTitle(rec.title) && rec.title !== known.title) {
          const at = Date.now()
          run(known, () => known.pendingTitle && titleCallEnded(known, { end: at }))
        }
        see(rec.id, rec)
        return
      }
      case "session.deleted": {
        const rec = recordOf(p.info)
        if (!rec) return
        if (!state.sessions.has(rec.id)) {
          endUnknown(rec, "deleted")
          return
        }
        const s = see(rec.id, rec)
        run(s, () => end(s, "deleted"))
        return
      }
      case "session.idle": {
        const s = see(p.sessionID)
        run(s, () => idle(s))
        void coachIdle(s)
        return
      }
      case "session.compacted": {
        const s = see(p.sessionID)
        if (s && !s.parentID && !blocked(s)) run(s, () => hookText("opencode-compact", base(s)))
        return
      }
      case "session.error": {
        const s = see(p.sessionID)
        if (s && !s.parentID && !blocked(s) && p.error?.name === "MessageAbortedError") {
          run(s, () => hookText("opencode-interrupt", base(s)))
        }
        return
      }
      case "message.updated": {
        const info = p.info
        if (info?.role !== "assistant" || typeof info.id !== "string") return
        const s = see(info.sessionID)
        run(s, () => onAssistant1(s, info))
        return
      }
      case "message.part.updated": {
        const part = p.part
        if (!part || typeof part.messageID !== "string") return
        if (part.type === "text") {
          const s = see(part.sessionID)
          run(s, () => keepText1(s, part))
        } else if (part.type === "tool") {
          const s = see(part.sessionID)
          run(s, () => onToolPart1(s, part, mcpServers))
        } else if (part.type === "step-start" || part.type === "step-finish") {
          const s = see(part.sessionID)
          run(s, () => remember(entry1(s).steps, part.messageID))
        } else if (part.type === "compaction") {
          const s = see(part.sessionID)
          run(s, () =>
            remember(
              entry1(s).compactions,
              part.messageID,
              {
                reason: part.auto === false ? "manual" : "auto",
                preTokens: positiveInt(part.preTokens ?? part.pre_tokens ?? part.tokensBefore ?? part.tokens_before),
                postTokens: positiveInt(part.postTokens ?? part.post_tokens ?? part.tokensAfter ?? part.tokens_after),
              },
              MAX_SMALL,
            ),
          )
        }
        return
      }
      case "permission.asked": {
        const s = see(p.sessionID)
        if (typeof p.id === "string" && p.tool?.messageID && p.tool?.callID) {
          const id = qualify(p.tool.messageID, p.tool.callID)
          run(s, () => remember(s.asked, p.id, id, MAX_SMALL))
        }
        return
      }
      case "permission.replied": {
        const s = see(p.sessionID)
        if ((p.reply ?? p.response) === "reject") {
          run(s, () => {
            const id = s.asked.get(p.requestID)
            if (id) remember(s.rejected, id, undefined, MAX_SMALL)
          })
        }
        return
      }
    }
  }

  return {
    event: guard(async ({ event } = {}) => onEvent(event)),

    config: guard(async (cfg) => {
      for (const name of Object.keys(cfg?.mcp ?? {})) remember(mcpServers, name, undefined, MAX_SMALL)
    }),

    "chat.message": guard(async (inp, out) => {
      const s = see(inp?.sessionID)
      if (!s) return
      const msg = out?.message ?? {}
      const parts = Array.isArray(out?.parts) ? out.parts : []
      const pr = {
        messageID: msg.id ?? inp?.messageID,
        text: parts.filter((x) => x?.type === "text" && x.synthetic !== true).map((x) => str(x.text)).join("\n"),
        agent: msg.agent ?? inp?.agent ?? undefined,
        model: msg.model?.modelID ?? inp?.model?.modelID,
        provider: msg.model?.providerID ?? inp?.model?.providerID,
        time: num(msg.time?.created),
      }
      await run(s, async () => {
        if (pr.messageID) {
          const e = entry1(s)
          remember(e.prompts, pr.messageID)
          e.lastPrompt = pr.messageID
        }
        prompt(s, pr)
        const directory = s.directory
        const current = () => !s.parentID && !blocked(s) && s.directory === directory && s.askedDirectory === directory
        if (!pr.messageID || !Array.isArray(out?.parts) || !current()) return
        if (parts.length && parts.every((x) => x?.synthetic === true)) return
        const normalized = pr.text.trim().toLowerCase().replace(/\s+/g, " ")
        const command = pr.text.length <= 64 && /^\s*["'`]?\s*terma\s+\S/i.test(pr.text) ? { prompt: pr.text } : {}
        if (!command.prompt && byteLen(normalized) >= 12) command.prompt_hash = sha(normalized)
        const note = await hookText("opencode-notify", { ...base(s), turn_id: pr.messageID, ...command })
        if (note && current()) out.parts.push(notePart(inp.sessionID, pr.messageID, note))
      })
    }),

    "tool.execute.before": guard(async (inp, out) => {
      const s = see(inp?.sessionID)
      if (!s || s.parentID || typeof inp?.callID !== "string") return
      const args = out?.args
      run(s, () => {
        const messageID = entry1(s).coachTurns.get(inp.callID)?.messageID
        remember(s.coachStarts, inp.callID, { args, directory: s.directory, messageID }, MAX_SMALL)
      })
    }),

    "tool.execute.after": guard(async (inp, out) => {
      const s = see(inp?.sessionID)
      if (!s || s.parentID || blocked(s) || typeof inp?.tool !== "string") return
      const exit = out?.metadata?.exit
      const observeOnly = typeof out?.output !== "string"
      const failed = Number.isInteger(exit) && exit !== 0
      const error = failed ? truncate(str(out?.output), MAX_COACH_ERROR) || undefined : undefined
      let payload
      await run(s, () => {
        const begun = s.coachStarts.get(inp.callID)
        s.coachStarts.delete(inp.callID)
        if (s.parentID || !coachable(s, begun)) return
        const current = entry1(s).coachTurns.get(inp.callID)
        const messageID = begun?.messageID ?? current?.messageID
        payload = { ...base(s), turn_id: current?.turn, observe_only: observeOnly || undefined, tool: inp.tool, call_id: messageID ? qualify(messageID, inp.callID) : undefined, args: inp.args ?? begun?.args, failed, error }
      })
      if (!payload) return
      const text = await hookText("opencode-tool", payload)
      if (!text || observeOnly) return
      remember(s.uncoached, inp.callID, out.output, MAX_SMALL)
      out.output += "\n\n" + text
    }),

    "chat.params": guard(async (inp) => {
      const ctxMeta = extractContextMeta(inp?.model, inp)
      if ((ctxMeta.window > 0 || ctxMeta.threshold > 0) && inp?.sessionID) {
        const s = see(inp.sessionID)
        if (s) run(s, () => applyContextMeta(s, ctxMeta))
      }
      if (inp?.agent !== "title" || typeof inp?.message?.id !== "string") return
      const s = see(inp.sessionID)
      const c = { id: "title:" + inp.message.id, model: inp.model?.id, provider: inp.model?.providerID, agent: "title", start: Date.now() }
      run(s, () => titleCallStarted(s, c))
    }),

    dispose: guard(async () => {
      await shutdown(owner)
      const left = warnedAt ? LOG_SETTLE_MS - (Date.now() - warnedAt) : 0
      if (left > 0) await sleep(left)
    }),
  }
}

function isOpenCode2(ctx) {
  return typeof ctx?.event?.subscribe === "function" && typeof ctx?.session?.hook === "function" && /^[2-9]\d*\./.test(String(ctx?.app?.version ?? ""))
}

const EVENTS2 = new Set([
  "session.created",
  "session.moved",
  "session.deleted",
  "session.inbox.delivered",
  "session.step.started",
  "session.step.ended",
  "session.step.failed",
  "session.text.ended",
  "session.tool.input.started",
  "session.tool.called",
  "session.tool.progress",
  "session.tool.success",
  "session.tool.failed",
  "permission.asked",
  "session.renamed",
  "session.usage.updated",
  "session.compaction.started",
  "session.compaction.ended",
  "session.compaction.failed",
  "session.execution.succeeded",
  "session.execution.failed",
  "session.execution.interrupted",
])

function data2(s) {
  const e = s.entry
  if (!e.steps) {
    e.turn = ""
    e.lastPrompt = ""
    e.prompts = new Set()
    e.steps = new Map()
    e.tools = new Map()
    e.asked = new Set()
    e.code = new Map()
    e.usage = null
    e.ended = []
    e.unsure = false
    e.titleRise = null
    e.compactionRequest = null
    e.compaction = null
    e.movedFrom = ""
    e.floor = 0
    e.stamps = new Map()
  }
  return e
}

function begun2(e, turn, t) {
  const stamp = e.stamps.get(turn)
  return stamp !== undefined && t < stamp ? stamp : t
}

function unexplainedRise2(e, now) {
  const prev = e.usage ?? totals2(null)
  e.usage = now
  const r = {}
  for (const k of Object.keys(now)) r[k] = now[k] - prev[k]
  r.cost = Number(r.cost.toFixed(12))
  const step = e.ended.findIndex((u) => Object.keys(r).every((k) => (k === "cost" ? Number(u.cost.toFixed(12)) : u[k]) === r[k]))
  if (step >= 0) e.ended.splice(step, 1)
  const values = Object.values(r)
  return step < 0 && !e.compaction && values.every((v) => v >= 0) && values.some((v) => v > 0) ? r : null
}

function totals2(rec) {
  const t = rec?.tokens ?? {}
  return {
    cost: num(rec?.cost) ?? 0,
    input: num(t.input) ?? 0,
    output: num(t.output) ?? 0,
    reasoning: num(t.reasoning) ?? 0,
    cacheRead: num(t.cache?.read) ?? 0,
    cacheWrite: num(t.cache?.write) ?? 0,
  }
}

function tokens2(t) {
  if (!t || typeof t !== "object") return undefined
  return { input: t.input, output: t.output, reasoning: t.reasoning, cacheRead: t.cache?.read, cacheWrite: t.cache?.write }
}

function texts2(content) {
  return Array.isArray(content) ? content.filter((p) => p?.type === "text").map((p) => str(p.text)).join("\n") : ""
}

function filesOf2(s, name, input, metadata) {
  let list = []
  if (name === "read" || name === "write" || name === "edit") list = [input?.path]
  else if (name === "patch" && Array.isArray(metadata?.files)) list = metadata.files.flatMap((f) => [f?.file, /^Index: (.+)$/m.exec(str(f?.patch))?.[1]])
  const files = list
    .filter((f) => typeof f === "string" && f)
    .map((f) => (isAbsolute(f) || !s.directory ? f : resolve(s.directory, f)))
  return [...new Set(files)]
}

function mcpOf2(info) {
  const id = info?.id
  const name = info?.name
  if (typeof id !== "string" || typeof name !== "string" || !name || id.length <= name.length + 1 || !id.endsWith("_" + name)) return undefined
  return { server: id.slice(0, -(name.length + 1)), tool: name }
}

function pendingTool2(e, d) {
  const q = qualify(d.assistantMessageID, d.id)
  let t = e.tools.get(q)
  if (!t) {
    t = { messageID: str(d.assistantMessageID), callID: str(d.id), name: "", turn: e.steps.get(d.assistantMessageID)?.turn ?? e.turn }
    remember(e.tools, q, t, MAX_SMALL)
  }
  return t
}

function handle2(s, event) {
  const e = data2(s)
  const d = event.data ?? {}
  const at = num(event.created)
  const rise = e.titleRise
  if (event.type !== "session.usage.updated") e.titleRise = null
  switch (event.type) {
    case "session.inbox.delivered":
      if (e.prompts.has(d.inboxID)) e.turn = d.inboxID
      return
    case "session.step.started": {
      const id = str(d.assistantMessageID)
      if (!id) return
      applyContextMeta(s, extractContextMeta(d.model, d))
      let step = e.steps.get(id)
      if (!step) {
        step = { turn: e.turn }
        remember(e.steps, id, step, MAX_SMALL)
      }
      step.agent = str(d.agent)
      step.model = str(d.model?.id)
      step.provider = str(d.model?.providerID)
      step.start = num(d.started) ?? at
      step.texts = new Map()
      return
    }
    case "session.text.ended": {
      const step = e.steps.get(d.assistantMessageID)
      if (!step) return
      const ordinal = num(d.ordinal) ?? step.texts.size
      if (!step.texts.has(ordinal) && step.texts.size >= MAX_SMALL) return
      step.texts.set(ordinal, str(d.text))
      return
    }
    case "session.step.ended":
    case "session.step.failed": {
      const id = str(d.assistantMessageID)
      if (!id || s.doneCalls.has(id)) return
      remember(s.doneCalls, id)
      const failed = event.type === "session.step.failed"
      const used = totals2(d)
      if (Object.values(used).some((v) => v > 0)) {
        e.ended.push(used)
        if (e.ended.length > 8) e.ended.shift()
      }
      const step = e.steps.get(id)
      e.steps.delete(id)
      if (!step) return
      const ctxMeta = extractContextMeta(d.model, d)
      const text = [...step.texts.entries()]
        .sort((a, b) => a[0] - b[0])
        .map(([, t]) => t)
        .filter((t) => t)
        .join("\n\n")
      e.reply = text
      call(s, {
        id,
        messageID: id,
        turn: step.turn || undefined,
        model: step.model,
        provider: step.provider,
        agent: step.agent,
        contextWindow: ctxMeta.window,
        compactionThreshold: ctxMeta.threshold,
        start: begun2(e, step.turn, step.start),
        end: begun2(e, step.turn, at),
        tokens: tokens2(d.tokens),
        cost: d.cost,
        finish: d.finish,
        text,
        error: failed ? { type: d.error?.type, message: d.error?.message } : undefined,
      })
      return
    }
    case "session.tool.input.started":
      pendingTool2(e, d).name = str(d.name)
      return
    case "session.tool.called": {
      const t = pendingTool2(e, d)
      t.input = d.input
      t.start = at
      return
    }
    case "session.tool.progress": {
      const t = e.tools.get(qualify(d.assistantMessageID, d.id))
      if (t && typeof d.metadata?.sessionID === "string") t.subagent ||= d.metadata.sessionID
      return
    }
    case "permission.asked":
      if (d.source?.type === "tool" && d.source.messageID && d.source.id) remember(e.asked, qualify(d.source.messageID, d.source.id), undefined, MAX_SMALL)
      return
    case "session.tool.success":
    case "session.tool.failed":
      return endTool2(s, e, event)
    case "session.usage.updated":
      e.titleRise = unexplainedRise2(e, totals2(d))
      return
    case "session.renamed": {
      const unsure = e.unsure
      e.unsure = false
      let end = begun2(e, s.pendingTitle?.turn ?? e.lastPrompt, at)
      if (end !== undefined && s.pendingTitle?.start > end) end = s.pendingTitle.start
      if (rise && !unsure) {
        const { cost, ...tokens } = rise
        titleCallEnded(s, { end, tokens, cost })
      } else {
        titleCallEnded(s, { end })
      }
      const text = str(d.title)
      if (!text) return
      s.title = text
      title(s, { title: text, time: end })
      return
    }
    case "session.compaction.started":
      e.compaction = { inputID: str(d.inputID), reason: str(d.reason), start: at }
      return
    case "session.compaction.ended":
    case "session.compaction.failed": {
      const c = e.compaction ?? { inputID: str(d.inputID), reason: str(d.reason), start: at }
      e.compaction = null
      const id = "compaction:" + (c.inputID || str(event.id))
      if (s.doneCalls.has(id)) return
      remember(s.doneCalls, id)
      const req = e.compactionRequest ?? {}
      e.compactionRequest = null
      const failed = event.type === "session.compaction.failed"
      const ctxMeta = extractContextMeta(d.model, d)
      call(s, {
        id,
        kind: "compaction",
        model: d.model?.id ?? req.model,
        provider: d.model?.providerID ?? req.provider,
        agent: req.agent,
        contextWindow: ctxMeta.window || req.contextWindow || 0,
        compactionThreshold: ctxMeta.threshold || req.compactionThreshold || 0,
        preTokens: positiveInt(d.preTokens ?? d.pre_tokens ?? d.tokensBefore ?? d.tokens_before),
        postTokens: positiveInt(d.postTokens ?? d.post_tokens ?? d.tokensAfter ?? d.tokens_after),
        start: c.start,
        end: at,
        tokens: tokens2(d.tokens),
        cost: d.cost,
        text: failed ? undefined : d.text,
        error: failed ? { type: d.error?.type, message: d.error?.message } : undefined,
        compactionReason: str(d.reason) || c.reason,
      })
      return failed || s.parentID ? undefined : hookText("opencode-compact", base(s))
    }
    case "session.execution.succeeded":
    case "session.execution.failed":
    case "session.execution.interrupted":
      idle(s)
      return
  }
}

function endTool2(s, e, event) {
  const d = event.data ?? {}
  const q = qualify(d.assistantMessageID, d.id)
  if (s.doneTools.has(q)) return
  remember(s.doneTools, q)
  const t = e.tools.get(q)
  e.tools.delete(q)
  const asked = e.asked.delete(q)
  const begun = e.code.get(q)
  e.code.delete(q)
  if (!t?.name) return
  const ok = event.type === "session.tool.success"
  const end = num(event.created)
  const status = ok ? "completed" : d.error?.type === "permission.rejected" ? "denied" : "error"
  if (status === "error" && !s.parentID && coachable(s, begun)) {
    const payload = { ...base(s), turn_id: t.turn || undefined, observe_only: true, tool: t.name, call_id: q, args: t.input, failed: true, error: truncate(str(d.error?.message), MAX_COACH_ERROR) }
    run(s, () => hookText("opencode-tool", payload))
  }
  tool(s, {
    messageID: t.messageID,
    callID: t.callID,
    name: t.name,
    turn: t.turn || undefined,
    start: begun2(e, t.turn, t.start ?? end),
    end: begun2(e, t.turn, end),
    status,
    denial: asked ? "ask" : "rule",
    exitCode: num(d.metadata?.exit),
    input: t.input,
    output: ok ? texts2(d.content) : str(d.error?.message),
    files: filesOf2(s, t.name, t.input, d.metadata),
    mcp: t.mcp,
    subagentSession: t.name === "subagent" ? t.subagent || str(d.metadata?.sessionID) || undefined : undefined,
  })
}

function codeCall2(s, input, at) {
  const e = data2(s)
  const q = qualify(input.messageID, input.id)
  const mcp = mcpOf2(input.info)
  const pending = e.tools.get(q)
  if (pending) {
    if (mcp) pending.mcp = mcp
    return
  }
  if (s.doneTools.has(q)) return
  remember(s.doneTools, q)
  const begun = e.code.get(q)
  const turn = e.steps.get(input.messageID)?.turn ?? e.turn
  const ok = input.status === "completed"
  tool(s, {
    messageID: str(input.messageID),
    callID: str(input.id),
    name: str(input.tool),
    turn: turn || undefined,
    start: begun2(e, turn, begun?.at ?? at),
    end: begun2(e, turn, at),
    status: ok ? "completed" : "error",
    input: input.input,
    output: ok ? (typeof input.result?.output === "string" ? input.result.output : texts2(input.result?.content)) : str(input.error?.message),
    mcp,
    policy: begun?.policy,
  })
}

function content2(result) {
  if (typeof result.content === "string") return [{ type: "text", text: result.content }]
  if (Array.isArray(result.content) && result.content.length > 0) return result.content
  if (result.output === undefined) return []
  return [{ type: "text", text: typeof result.output === "string" ? result.output : JSON.stringify(result.output) ?? String(result.output) }]
}

async function coachTool2(s, input) {
  if (input.status !== "completed" || !input.result) return
  let payload
  await run(s, () => {
    const e = data2(s)
    if (s.parentID || !coachable(s, e.code.get(qualify(input.messageID, input.id)))) return
    const exit = input.result.metadata?.exit
    const failed = Number.isInteger(exit) && exit !== 0
    payload = {
      ...base(s),
      turn_id: e.steps.get(input.messageID)?.turn || e.turn || undefined,
      observe_only: input.codemode === true || undefined,
      tool: str(input.tool),
      call_id: qualify(input.messageID, input.id),
      args: input.input,
      failed,
      error: failed ? truncate(str(input.result.output?.output), MAX_COACH_ERROR) || undefined : undefined,
    }
  })
  if (!payload?.tool) return
  const text = await hookText("opencode-tool", payload)
  if (!text || payload.observe_only) return
  const content = content2(input.result)
  remember(s.uncoached, input.id, texts2(content), MAX_SMALL)
  input.result.content = [...content, { type: "text", text }]
}

async function coachEnd2(s, event) {
  if (s.parentID) return
  const e = data2(s)
  const reply = e.reply ?? ""
  e.reply = ""
  if (event.type === "session.execution.interrupted" && event.data?.reason === "user") await hookText("opencode-interrupt", base(s))
  await hookText("opencode-stop", { ...base(s), reply: truncate(reply, MAX_TEXT) })
}

async function setup(ctx) {
  if (!isOpenCode2(ctx)) return
  if (!CONFIG || typeof CONFIG.endpoint !== "string" || !CONFIG.endpoint) return
  const ownerOf = (directory) => "opencode2:" + directory
  const here = str(ctx.location?.directory)
  const owner = here ? ownerOf(here) : "opencode2:" + ++state.owners
  const version = String(ctx.app.version)
  loggers.push((message) => console.error(message))
  if (loggers.length > 8) loggers.shift()

  const lookup = (id) => async () => {
    if (typeof ctx.session?.get !== "function") return null
    const rec = await ctx.session.get({ sessionID: id })
    if (!rec || typeof rec !== "object" || rec.id !== id) return null
    const s = state.sessions.get(id)
    if (s) data2(s).usage ??= totals2(rec)
    const named = str(rec.title)
    if (s && named) {
      const at = Date.now()
      run(s, () => title(s, { title: named, time: at }))
    }
    return {
      id,
      parentID: str(rec.parentID),
      directory: (s && data2(s).movedFrom) || str(rec.location?.directory),
      version,
      created: num(rec.time?.created) ?? 0,
      title: "",
    }
  }
  const see = (id, record, directory) => {
    const first = typeof id === "string" && !state.sessions.has(id)
    const s = sight(id, { record, fetch: lookup(id), owner: directory ? ownerOf(directory) : owner })
    if (s && first) run(s, () => void (data2(s).floor = Math.max(data2(s).floor, Date.now())))
    return s
  }
  const guard = (fn) => async (input) => {
    try {
      await fn(input ?? {})
    } catch {
    }
  }

  function onEvent(event) {
    if (!EVENTS2.has(event?.type) || !fresh(event)) return
    const d = event.data ?? {}
    const id = d.sessionID
    if (typeof id !== "string" || !id) return
    const directory = str(event.location?.directory)
    let s
    switch (event.type) {
      case "session.created": {
        const created = str(d.location?.directory) || directory
        s = see(id, { id, parentID: str(d.parentID), directory: created, version: str(d.version) || version, created: num(event.created) ?? 0, title: str(d.title) }, created)
        break
      }
      case "session.deleted":
        if (!state.sessions.has(id)) {
          endUnknown({ id, directory: str(event.location?.directory), parentID: "" }, "deleted")
          return
        }
        s = see(id)
        run(s, () => end(s, "deleted"))
        return
      case "session.moved": {
        const to = str(d.location?.directory)
        s = see(id, undefined, directory)
        if (!s.known && directory) data2(s).movedFrom ||= directory
        if (to) {
          run(s, async () => {
            if (to === s.directory) return
            s.askedDirectory = to
            s.directory = to
            s.policy = repoPolicy(to)
            if (!(await runHook(s, "opencode-prompt", base(s)))) {
              darken(s)
              return
            }
            s.movedAt = Date.now() + 1
          })
        }
        break
      }
      default:
        s = see(id, undefined, directory)
    }
    run(s, () => handle2(s, event))
    if (event.type.startsWith("session.execution.")) run(s, () => coachEnd2(s, event))
  }

  const hooks = {
    session: {
      prompt: async (input) => {
        const s = see(input.sessionID)
        if (!s) return
        const pr = { messageID: str(input.messageID), text: str(input.prompt?.text) }
        const asked = Date.now()
        run(s, () => {
          const e = data2(s)
          if (pr.messageID) {
            remember(e.prompts, pr.messageID, undefined, MAX_SMALL)
            e.lastPrompt = pr.messageID
          }
          pr.time = Math.max(asked, e.floor, s.movedAt)
          if (pr.messageID) remember(e.stamps, pr.messageID, pr.time, MAX_SMALL)
          prompt(s, pr)
          if (!pr.messageID || s.parentID || s.askedDirectory !== s.directory) return
          const normalized = pr.text.trim().toLowerCase().replace(/\s+/g, " ")
          const said = pr.text.length <= 64 && /^\s*["'`]?\s*terma\s+\S/i.test(pr.text) ? { prompt: pr.text } : { prompt_hash: byteLen(normalized) >= 12 ? sha(normalized) : undefined }
          return hookText("opencode-notify", { ...base(s), turn_id: pr.messageID, observe_only: true, ...said })
        })
      },
      title: async (input) => {
        const s = see(input.sessionID)
        if (!s) return
        const start = Date.now()
        const model = input.model?.id
        const provider = input.model?.providerID
        run(s, () => {
          const id = "title:" + (data2(s).lastPrompt || s.id)
          if (s.pendingTitle?.id === id) {
            s.pendingTitle.model = model
            s.pendingTitle.provider = provider
            return
          }
          const turn = data2(s).lastPrompt
          titleCallStarted(s, { id, model, provider, agent: "title", turn, start: begun2(data2(s), turn, start) })
        })
      },
      generate: async (input) => {
        const s = see(input.sessionID)
        if (!s) return
        run(s, () => {
          data2(s).unsure = true
        })
      },
      compaction: async (input) => {
        const s = see(input.sessionID)
        if (!s) return
        const ctxMeta = extractContextMeta(input.model, input)
        const req = {
          model: input.model?.id,
          provider: input.model?.providerID,
          agent: input.agent,
          contextWindow: ctxMeta.window,
          compactionThreshold: ctxMeta.threshold,
        }
        run(s, () => {
          applyContextMeta(s, ctxMeta)
          data2(s).compactionRequest = req
        })
      },
    },
    tool: {
      "execute.before": async (input) => {
        const s = see(input.sessionID)
        if (!s || typeof input.id !== "string") return
        const at = Date.now()
        run(s, () => remember(data2(s).code, qualify(input.messageID, input.id), { at, directory: s.directory, policy: s.policy }, MAX_SMALL))
      },
      "execute.after": async (input) => {
        if (typeof input.id !== "string") return
        const s = see(input.sessionID)
        if (!s) return
        if (input.codemode === true) {
          const at = Date.now()
          run(s, () => codeCall2(s, input, at))
        }
        await coachTool2(s, input)
        if (input.codemode === true) run(s, () => data2(s).code.delete(qualify(input.messageID, input.id)))
      },
    },
  }
  for (const [domain, fns] of Object.entries(hooks)) {
    for (const [name, fn] of Object.entries(fns)) {
      try {
        await ctx[domain].hook(name, guard(fn))
      } catch {}
    }
  }

  ;(async () => {
    try {
      for await (const event of ctx.event.subscribe()) {
        try {
          onEvent(event)
        } catch {
        }
      }
    } catch {
    }
  })()

  return async () => {
    try {
      await shutdown(owner)
    } catch {}
  }
}

configure(state, CONFIG)

export default { id: "terma", server, setup }
