// attn's plugin for OpenCode: written by attn install hooks, removed by attn uninstall hooks.
//
// OpenCode's server loads it once for each folder it opens. It tells attn
// that the server runs, as it starts and every beat after, and hands attn
// each event that says what a session is doing, each by running attn hook
// opencode, detached and never waited on: OpenCode never waits on attn,
// and an attn that is missing or fails changes nothing here. attn trims
// each event to what it reads; nothing here keeps any.
import { spawn } from "node:child_process"

const attn = {{.Attn}}
const events = new Set({{.Events}})
const beat = {{.Beat}}

function hand(kind, input) {
  try {
    const child = spawn(attn, ["hook", "opencode", kind], { detached: true, stdio: ["pipe", "ignore", "ignore"] })
    child.on("error", () => {})
    child.stdin.on("error", () => {})
    child.stdin.end(input === undefined ? "" : JSON.stringify(input))
    child.unref()
  } catch {}
}

export default {
  id: "attn",
  setup(ctx) {
    hand("server")
    const timer = setInterval(() => hand("server"), beat)
    const stop = new AbortController()
    ;(async () => {
      for await (const event of ctx.event.subscribe({ signal: stop.signal })) {
        if (!events.has(event.type)) continue
        if (event.type === "session.status" && event.data?.status?.type !== "retry") continue
        hand("event", event)
      }
    })().catch(() => {})
    return () => {
      clearInterval(timer)
      stop.abort()
    }
  },
}
