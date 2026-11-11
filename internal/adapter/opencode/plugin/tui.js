// attn's plugin for OpenCode: written by attn install hooks, removed by attn uninstall hooks.
//
// Each OpenCode TUI loads it as it starts. Every second it reads the
// TUI's tabs and the session on its screen, with each tab's model and that
// model's context window as the TUI has them loaded (it loads none
// itself), and tells attn when they change, and every beat whatever they
// are, by running attn hook opencode tabs, detached and never waited on:
// the TUI never waits on attn, and an attn that is missing or fails
// changes nothing here. As the TUI closes, it says so. Each report names
// the TUI's pid: the TUI exits right after its closing report, often
// before attn hook opencode can see whose child it was.
import { spawn } from "node:child_process"

const attn = {{.Attn}}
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
    let said = ""
    let saidAt = 0
    // The model of a tab's session, and its window, as the TUI has them;
    // nothing where it hasn't loaded them.
    const modelOf = (sessionID) => {
      try {
        const session = ctx.data.session.get(sessionID)
        const ref = session && session.model
        if (!ref) return {}
        const models = ctx.data.location.model.list(session.location)
        const info = models && models.find((m) => m.providerID === ref.providerID && m.id === ref.id)
        return { model: ref.providerID + "/" + ref.id, window: info && info.limit ? info.limit.context : undefined }
      } catch {
        return {}
      }
    }
    const reading = () => {
      const route = ctx.ui.router.current()
      return {
        tabs: ctx.ui.tabs.list().map((tab) => ({
          sessionID: tab.sessionID,
          active: tab.active,
          busy: tab.busy,
          attention: tab.attention,
          ...modelOf(tab.sessionID),
        })),
        screen: route && route.type === "session" ? route.sessionID : "",
        version: ctx.app.version,
        pid: process.pid,
      }
    }
    const look = () => {
      try {
        const now = reading()
        const text = JSON.stringify(now)
        if (text === said && Date.now() - saidAt < beat) return
        said = text
        saidAt = Date.now()
        hand("tabs", now)
      } catch {}
    }
    look()
    const timer = setInterval(look, 1000)
    return () => {
      clearInterval(timer)
      hand("tabs", { tabs: [], screen: "", version: ctx.app.version, closing: true, pid: process.pid })
    }
  },
}
