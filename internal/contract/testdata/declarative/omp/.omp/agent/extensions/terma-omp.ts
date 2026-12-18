// Terma extension for OMP.

const CONFIG: TermaConfig | null = {"version":1,"hookCommand":["/usr/local/bin/terma","hook"],"relay":"http://127.0.0.1:43180"} /* terma:config */

import { spawn } from "node:child_process"
import { closeSync, openSync, readSync } from "node:fs"
import { basename, dirname } from "node:path"

type TermaConfig = {
  version: 1
  hookCommand: string[]
  relay: string
}

const HOOK_TIMEOUT_MS = 2000, HOOK_KILL_GRACE_MS = 250, MAX_HOOK_QUEUE = 64, PROMPT_TIMEOUT_MS = 5000, MAX_PROMPT_OUTPUT = 1 << 20

function spawnHook(event: string, payload: Record<string, unknown>, untilExit = false, timeoutMs = 0, out?: Buffer[]): { result: Promise<boolean>; exit: Promise<void> } {
  if (!CONFIG) return { result: Promise.resolve(false), exit: Promise.resolve() }
  let resolveExit!: () => void
  const exit = new Promise<void>((r) => { resolveExit = r })
  const result = new Promise<boolean>((resolve) => {
    let settled = false, exited = false, child: ReturnType<typeof spawn> | null = null, timer: any, killTimer: any
    const finish = (ok: boolean) => { if (!settled) { settled = true; clearTimeout(timer); clearTimeout(killTimer); resolve(ok) } }
    const markExited = () => { if (!exited) { exited = true; clearTimeout(timer); clearTimeout(killTimer); resolveExit() } }
    const sendKill = (sig: NodeJS.Signals) => { try { child?.kill(sig) } catch (err: any) { if (err?.code === "ESRCH") markExited() } }
    try {
      const [cmd, ...args] = CONFIG!.hookCommand
      child = spawn(cmd, [...args, event], { stdio: ["pipe", out ? "pipe" : "ignore", "ignore"], detached: false })
      if (out && child.stdout) {
        let size = 0
        child.stdout.on("data", (chunk: Buffer) => { size += chunk.length; if (size > MAX_PROMPT_OUTPUT) out.length = 0; else out.push(chunk) })
        child.stdout.on("error", () => finish(false))
      }
      child.on("error", (err: any) => { if (!child?.pid || err?.code === "ESRCH") markExited(); finish(false) })
      child.on("close", (code: number | null) => { markExited(); if (untilExit) finish(code === 0) })
      child.stdin.on("error", () => { if (!untilExit) finish(false) })
      if (untilExit && timeoutMs > 0) {
        timer = setTimeout(() => {
          if (!child) { markExited(); return finish(false) }
          sendKill("SIGTERM")
          killTimer = setTimeout(() => { sendKill("SIGKILL"); child?.unref?.(); finish(false) }, HOOK_KILL_GRACE_MS)
          killTimer?.unref?.()
        }, timeoutMs)
        timer?.unref?.()
      }
      child.stdin.end(JSON.stringify(payload), () => { if (!untilExit) finish(true) })
    } catch { markExited(); finish(false) }
  })
  return { result, exit }
}

function termaHook(event: string, payload: Record<string, unknown>, untilExit = false, timeoutMs = 0): Promise<boolean> {
  return spawnHook(event, payload, untilExit, timeoutMs).result
}

async function hookOutput(event: string, payload: Record<string, unknown>, timeoutMs: number): Promise<string> {
  try {
    const out: Buffer[] = []
    if (!(await spawnHook(event, payload, true, timeoutMs, out).result)) return ""
    return Buffer.concat(out).toString("utf8").trim()
  } catch {
    return ""
  }
}

let session = ""

function sessionOf(ctx: any): string {
  const own = ctx && ctx.sessionManager && typeof ctx.sessionManager.getSessionId === "function" ? ctx.sessionManager.getSessionId() : ""
  return own ? String(own) : session
}

const titled = new Map<string, string>()
let titles: Promise<void> = Promise.resolve()

function sendTitle(ctx: any): Promise<void> {
  try {
    const sm = ctx && ctx.sessionManager
    const name = sm && typeof sm.getSessionName === "function" ? sm.getSessionName() : undefined
    const s = sessionOf(ctx)
    if (typeof name !== "string" || !name.trim() || !s || titled.get(s) === name) return titles
    titled.set(s, name)
    const payload = { session_id: s, cwd: ctx?.cwd, title: name }
    titles = titles.then(async () => {
      if (!(await termaHook("omp-title", payload, true)) && titled.get(s) === name) titled.delete(s)
    })
    return titles
  } catch {
    return Promise.resolve()
  }
}

function sendTitleBefore(ctx: any, ms: number): Promise<void> {
  return Promise.race([
    sendTitle(ctx),
    new Promise<void>((resolve) => {
      const t: any = setTimeout(resolve, ms)
      t?.unref?.()
    }),
  ])
}

function parentOf(ctx: any): string {
  try {
    const sm = ctx && ctx.sessionManager
    const parent = sm && typeof sm.getHeader === "function" ? sm.getHeader()?.parentSession : undefined
    const file = sm && typeof sm.getSessionFile === "function" ? sm.getSessionFile() : undefined
    if (typeof parent !== "string" || typeof file !== "string" || dirname(file) + ".jsonl" !== parent) return ""
    const m = /^\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d-\d{3}Z_(.+)\.jsonl$/.exec(basename(parent))
    if (m) return m[1]
    const head = Buffer.alloc(16 * 1024)
    const fd = openSync(parent, "r")
    const n = readSync(fd, head, 0, head.length, 0)
    closeSync(fd)
    for (const line of head.subarray(0, n).toString("utf8").split("\n")) {
      if (!line.includes('"type":"session"')) continue
      const id = JSON.parse(line).id
      return typeof id === "string" ? id : ""
    }
    return ""
  } catch {
    return ""
  }
}

function editedFiles(event: any): string[] {
  if (event?.isError === true) return []
  const name = String(event?.toolName ?? "")
  const files: string[] = []
  const add = (p: unknown) => {
    if (typeof p === "string" && p && !files.includes(p)) files.push(p)
  }
  if (name === "write" && event?.details?.touchesNoFiles !== true) {
    const path = event?.input?.path
    add(event?.details?.resolvedPath || (typeof path === "string" && /^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(path) ? "" : path))
  }
  if (name === "edit" || name === "apply_patch") {
    const d = event?.details
    add(d?.path)
    add(d?.move)
    if (Array.isArray(d?.perFileResults)) {
      for (const r of d.perFileResults) {
        if (r && r.isError !== true) {
          add(r.path)
          add(r.move)
        }
      }
    }
  }
  return files
}

async function askForContent() {
  try {
    const omp: any = await import("@oh-my-pi/pi-utils")
    const to = (s: string) => String(omp.$otelEnv(`OTEL_EXPORTER_OTLP_${s}_ENDPOINT`) || omp.$otelEnv("OTEL_EXPORTER_OTLP_ENDPOINT") || "")
    if (["TRACES", "LOGS", "METRICS"].every((s) => to(s).startsWith(CONFIG!.relay + "/"))) {
      omp.claimOmpOtelEnvFileEntry("OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT", "full")
    }
  } catch {
  }
}

async function inPi(): Promise<boolean> {
  try {
    const host: any = await import("@earendil-works/pi-coding-agent")
    return host.CONFIG_DIR_NAME === ".pi"
  } catch {
    return false
  }
}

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
const SKILL_TOOLS = new Set(["skill", "read_skill", "load_skill", "use_skill", "invoke_skill", "get_skill"])

function normalizeSkillName(raw: string): string {
  let s = raw.trim().replace(/^\/+|\/+$/g, "")
  const ws = s.search(/\s/)
  if (ws >= 0) s = s.slice(0, ws)
  if (!s || s === "." || s === ".." || s.length > 128) return ""
  return s
}

function skillFromPath(p: unknown): string {
  if (typeof p !== "string") return ""
  const s = p.trim()
  if (!s) return ""
  if (s.startsWith("skill://")) {
    const rest = s.slice("skill://".length).replace(/^\/+/, "")
    return normalizeSkillName(rest.split("/")[0] || "")
  }
  const norm = s.replace(/\\/g, "/")
  const parts: string[] = []
  for (const seg of norm.split("/")) {
    if (!seg || seg === ".") continue
    if (seg === "..") {
      if (parts.length > 0 && parts[parts.length - 1] !== "..") parts.pop()
      else if (!norm.startsWith("/")) parts.push("..")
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

function extractToolSkill(toolName: string, input: any, resolvedPath?: unknown): string {
  const tn = toolName.trim().toLowerCase()
  if (SKILL_TOOLS.has(tn)) {
    if (input && typeof input === "object") {
      for (const k of ["skill", "skill_name", "skillName", "name", "id"]) {
        if (typeof input[k] === "string") {
          const v = normalizeSkillName(input[k])
          if (v) return v
        }
      }
      for (const k of ["path", "file_path", "filePath", "uri"]) {
        const v = skillFromPath(input[k])
        if (v) return v
      }
    }
    return ""
  }
  if (FILE_READ_TOOLS.has(tn)) {
    if (input && typeof input === "object") {
      for (const k of ["file_path", "filePath", "AbsolutePath", "absolute_path", "path", "target_file", "uri"]) {
        const v = skillFromPath(input[k])
        if (v) return v
      }
    }
    return skillFromPath(resolvedPath)
  }
  return ""
}

function extractPromptSkills(text: unknown): string[] {
  if (typeof text !== "string" || !text) return []
  const out: string[] = []
  const add = (n: string) => {
    const t = normalizeSkillName(n)
    if (t && !out.includes(t)) out.push(t)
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

export default async function (omp: any) {
  if (!CONFIG || (await inPi())) return
  await askForContent()
  let lifecycle: Promise<void> = Promise.resolve()
  let pending = 0
  const queuedHook = (event: string, payload: Record<string, unknown>): Promise<boolean> => {
    if (pending >= MAX_HOOK_QUEUE) return Promise.resolve(false)
    pending++
    const slot = lifecycle.then(() => spawnHook(event, payload, true, HOOK_TIMEOUT_MS))
    lifecycle = slot.then((s) => s.exit, () => undefined).finally(() => { pending-- })
    return new Promise<boolean>((resolve) => {
      let done = false
      const settle = (ok: boolean) => {
        if (done) return
        done = true
        clearTimeout(wait)
        resolve(ok)
      }
      const wait: any = setTimeout(() => settle(false), HOOK_TIMEOUT_MS + HOOK_KILL_GRACE_MS + 500)
      wait?.unref?.()
      slot.then((s) => s.result, () => false).then(settle, () => settle(false))
    })
  }

  const positiveInt = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) && v > 0 ? Math.trunc(v) : undefined)
  const contextOf = (ctx: any) => ({
    window: positiveInt(ctx?.model?.contextWindow ?? ctx?.contextWindow),
    threshold: positiveInt(ctx?.model?.compactionThreshold ?? ctx?.compactionThreshold),
  })
  const lastContext = new Map<string, string>()
  const emitContext = (ctx: any) => {
    const s = sessionOf(ctx)
    const c = contextOf(ctx)
    if (!s || (!c.window && !c.threshold)) return
    const key = `${ctx?.model?.id ?? ""}:${c.window ?? 0}:${c.threshold ?? 0}`
    if (lastContext.get(s) === key) return
    lastContext.delete(s)
    lastContext.set(s, key)
    while (lastContext.size > 256) lastContext.delete(lastContext.keys().next().value as string)
    void queuedHook("omp-context", {
      session_id: s,
      cwd: ctx?.cwd,
      model: ctx?.model?.id,
      context_window: c.window,
      compaction_threshold: c.threshold,
      parent_session_id: parentOf(ctx) || undefined,
    })
  }

  omp.on("session_start", (event: any, ctx: any) => {
    session = sessionOf(ctx)
    const parent = parentOf(ctx)
    const p = queuedHook("omp-session-start", { session_id: session, cwd: ctx?.cwd, model: ctx?.model?.id, reason: event?.reason, parent_session_id: parent || undefined }).then(() => undefined)
    emitContext(ctx)
    return p
  })

  omp.on("model_select", (_event: any, ctx: any) => {
    emitContext(ctx)
  })

  omp.on("session_compact", (event: any, ctx: any) => {
    const s = sessionOf(ctx)
    if (!s) return
    const c = contextOf(ctx)
    const entry = event?.compactionEntry ?? event
    void queuedHook("omp-compaction", {
      session_id: s,
      cwd: ctx?.cwd,
      model: ctx?.model?.id,
      trigger: typeof entry?.trigger === "string" ? entry.trigger : (typeof entry?.reason === "string" ? entry.reason : (event?.fromExtension === false ? "auto" : undefined)),
      pre_tokens: positiveInt(entry?.tokensBefore ?? entry?.preTokens ?? event?.tokensBefore),
      post_tokens: positiveInt(entry?.tokensAfter ?? entry?.postTokens ?? event?.tokensAfter),
      duration_ms: positiveInt(entry?.durationMs ?? entry?.duration ?? event?.durationMs ?? event?.duration),
      context_window: c.window,
      compaction_threshold: c.threshold,
      parent_session_id: parentOf(ctx) || undefined,
    })
  })

  omp.on("session_shutdown", async (_event: any, ctx: any) => {
    const s = sessionOf(ctx)
    const end = s ? queuedHook("omp-session-end", { session_id: s, cwd: ctx?.cwd }).then(() => undefined) : Promise.resolve()
    await Promise.all([end, sendTitleBefore(ctx, 1500)])
  })

  omp.on("session_before_switch", async (_event: any, ctx: any) => {
    await sendTitleBefore(ctx, 1500)
  })

  omp.on("before_agent_start", async (event: any, ctx: any) => {
    try {
      const s = sessionOf(ctx)
      const prompt = typeof event?.prompt === "string" ? event.prompt : ""
      const notes = coached(ctx) && !continued.has(s)
        ? hookOutput("omp-notify", { session_id: s, cwd: ctx?.cwd, prompt }, PROMPT_TIMEOUT_MS)
        : Promise.resolve("")
      const skills = extractPromptSkills(prompt)
      if (skills.length > 0 && s) {
        void queuedHook("omp-skill", { session_id: s, cwd: ctx?.cwd, skills, skill_source: "prompt", parent_session_id: parentOf(ctx) || undefined })
      }
      sendTitle(ctx)
      const text = await notes
      return text ? { message: { customType: "terma", content: text, display: false } } : undefined
    } catch {
      return undefined
    }
  })

  omp.on("input", async (event: any, ctx: any) => {
    try {
      if (event?.source !== "interactive" || ctx?.agent?.kind !== "main") return undefined
      const text = typeof event?.text === "string" ? event.text : ""
      if (text.length > 64 || !/^\s*["'`]?\s*terma\s+\S/i.test(text)) return undefined
      const msg = await hookOutput("omp-command", { text, session_id: sessionOf(ctx) || undefined }, PROMPT_TIMEOUT_MS)
      if (!msg) return undefined
      try {
        ctx?.ui?.notify?.(msg, "info")
      } catch {}
      return { handled: true }
    } catch {
      return undefined
    }
  })

  const coached = (ctx: any): string => (ctx?.agent?.kind === "main" && !parentOf(ctx) ? sessionOf(ctx) : "")
  const textOf = (content: any): string =>
    Array.isArray(content) ? content.filter((c: any) => c?.type === "text" && typeof c.text === "string").map((c: any) => c.text).join("\n") : typeof content === "string" ? content : ""
  const continued = new Set<string>()

  const coachEnd = async (event: any, ctx: any) => {
    const s = coached(ctx)
    if (!s || event?.willContinue === true) return
    const messages = Array.isArray(event?.messages) ? event.messages : []
    let last: any
    for (let i = messages.length - 1; i >= 0 && !last; i--) if (messages[i]?.role === "assistant") last = messages[i]
    const active = continued.delete(s)
    if (event?.aborted === true || last?.stopReason === "aborted") {
      await termaHook("omp-interrupt", { session_id: s, cwd: ctx?.cwd }, true, HOOK_TIMEOUT_MS)
      return
    }
    const reason = await hookOutput("omp-stop", { session_id: s, cwd: ctx?.cwd, reply: textOf(last?.content).slice(0, MAX_PROMPT_OUTPUT), active }, PROMPT_TIMEOUT_MS)
    if (!reason || typeof omp.sendMessage !== "function") return
    continued.add(s)
    omp.sendMessage({ customType: "terma", content: reason, display: true }, { triggerTurn: true })
  }

  omp.on("agent_end", async (event: any, ctx: any) => {
    sendTitle(ctx)
    try {
      await coachEnd(event, ctx)
    } catch {}
  })

  omp.on("tool_result", async (event: any, ctx: any) => {
    const s = sessionOf(ctx)
    const parent = parentOf(ctx) || undefined
    if (event?.isError !== true) {
      const skill = extractToolSkill(String(event?.toolName ?? ""), event?.input, event?.details?.resolvedPath)
      if (skill && s) {
        void queuedHook("omp-skill", {
          session_id: s,
          cwd: ctx?.cwd,
          skill_name: skill,
          skill_source: "tool",
          tool_name: String(event?.toolName ?? ""),
          tool_call_id: event?.toolCallId,
          parent_session_id: parent,
        })
      }
    }
    const files = editedFiles(event)
    if (files.length > 0) {
      void queuedHook("omp-file-edit", {
        session_id: s,
        cwd: ctx?.cwd,
        tool: String(event?.toolName ?? ""),
        files,
        tool_call_id: event?.toolCallId,
        parent_session_id: parent,
      })
    }
    const main = coached(ctx)
    if (!main) return undefined
    try {
      const failed = event?.isError === true
      const text = await hookOutput("omp-tool", {
        session_id: main,
        cwd: ctx?.cwd,
        tool: String(event?.toolName ?? ""),
        tool_call_id: event?.toolCallId,
        input: event?.input,
        files,
        failed,
        error: failed ? textOf(event?.content).slice(0, 2000) : undefined,
      }, HOOK_TIMEOUT_MS)
      if (!text) return undefined
      return { content: [...(Array.isArray(event?.content) ? event.content : []), { type: "text", text }] }
    } catch {
      return undefined
    }
  })
}
