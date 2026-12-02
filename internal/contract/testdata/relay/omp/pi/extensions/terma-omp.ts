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

const HOOK_TIMEOUT_MS = 2000, HOOK_KILL_GRACE_MS = 250, MAX_HOOK_QUEUE = 64

function spawnHook(event: string, payload: Record<string, unknown>, untilExit = false, timeoutMs = 0): { result: Promise<boolean>; exit: Promise<void> } {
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
      child = spawn(cmd, [...args, event], { stdio: ["pipe", "ignore", "ignore"], detached: false })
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

  omp.on("session_start", (event: any, ctx: any) => {
    session = sessionOf(ctx)
    const parent = parentOf(ctx)
    return queuedHook("omp-session-start", { session_id: session, cwd: ctx?.cwd, model: ctx?.model?.id, reason: event?.reason, parent_session_id: parent || undefined }).then(() => undefined)
  })

  omp.on("session_shutdown", async (_event: any, ctx: any) => {
    const s = sessionOf(ctx)
    const end = s ? queuedHook("omp-session-end", { session_id: s, cwd: ctx?.cwd }).then(() => undefined) : Promise.resolve()
    await Promise.all([end, sendTitleBefore(ctx, 1500)])
  })

  omp.on("session_before_switch", async (_event: any, ctx: any) => {
    await sendTitleBefore(ctx, 1500)
  })

  omp.on("before_agent_start", (_event: any, ctx: any) => {
    const s = sessionOf(ctx)
    void queuedHook("omp-prompt", { session_id: s, cwd: ctx?.cwd })
    sendTitle(ctx)
  })

  omp.on("agent_end", (_event: any, ctx: any) => {
    sendTitle(ctx)
  })

  omp.on("tool_result", (event: any, ctx: any) => {
    const files = editedFiles(event)
    if (files.length > 0) {
      void queuedHook("omp-file-edit", {
        session_id: sessionOf(ctx),
        cwd: ctx?.cwd,
        tool: String(event?.toolName ?? ""),
        files,
        tool_call_id: event?.toolCallId,
        parent_session_id: parentOf(ctx) || undefined,
      })
    }
  })
}
