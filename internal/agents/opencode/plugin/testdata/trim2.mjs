import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"

const CASES = [
  "01-plain",
  "02-tools",
  "03-failed-tool",
  "04a-denied-rule",
  "04b-denied-ask",
  "05-mcp",
  "06-write-edit",
  "07-patch",
  "08-commit",
  "09-subagent",
  "10-resume-fork",
  "11-api-error",
  "12-background-service",
  "13-tui-acp",
  "14-serve-compact-rename",
  "20-custom-provider-marked",
]
const SCRIPTED = { "2.0.0": ["sub", "retry", "always", "err", "mcp", "codemcp", "compact", "rel", "rm", "attach", "svc2"] }
SCRIPTED["2.4.1"] = [...SCRIPTED["2.0.0"], "svc"]

const EVENTS = new Set([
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
  "session.shell.started",
  "session.shell.ended",
])
const HOOKS = new Set([
  "session.prompt",
  "session.title",
  "session.compaction",
  "session.generate",
  "tool.execute.before",
  "tool.execute.after",
  "session.experimental.idle",
  "session.retry",
])
const HOOK_DROP = new Set(["system", "messages", "tools", "options", "headers"])

function trimRecord(r) {
  if (r.kind === "probe" && (r.name === "setup.context" || r.name === "setup")) {
    const directory = r.name === "setup" ? r.data.directory : r.data.location?.directory
    return { ...r, name: "setup", data: { directory, app: r.data.app } }
  }
  if (r.kind === "event") {
    if (!EVENTS.has(r.name)) return null
    const { durable, ...data } = r.data
    return { ...r, data }
  }
  if (r.kind === "hook") {
    if (!HOOKS.has(r.name)) return null
    return { ...r, data: Object.fromEntries(Object.entries(r.data).filter(([k]) => !HOOK_DROP.has(k))) }
  }
  if (r.kind === "lookup") return r
  return null
}

function trim(src, dest) {
  const lines = readFileSync(src, "utf8").split("\n").filter(Boolean)
  const kept = lines.map((l) => trimRecord(JSON.parse(l))).filter(Boolean)
  mkdirSync(dirname(dest), { recursive: true })
  writeFileSync(dest, kept.map((r) => JSON.stringify(r)).join("\n") + "\n")
}

const [real, scripted] = process.argv.slice(2)
if (!real || !scripted) {
  console.error("usage: node testdata/trim2.mjs <fixtures-scrubbed>/2.4.1 <scripted>")
  process.exit(2)
}
const here = dirname(fileURLToPath(import.meta.url))
for (const name of CASES) trim(join(real, name, "plugin-view.jsonl"), join(here, "2.4.1", name, "plugin-view.jsonl"))
for (const [version, cases] of Object.entries(SCRIPTED)) {
  for (const name of cases) {
    const src = join(scripted, version, name, "plugin-view.jsonl")
    if (!existsSync(src)) throw new Error("missing " + src)
    trim(src, join(here, "2.x-scripted", version, name, "plugin-view.jsonl"))
  }
}
