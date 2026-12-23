// attn's plugin for OpenCode: written by attn install hooks, removed by attn uninstall hooks.
//
// Each OpenCode TUI loads it as it starts. Every second it reads the
// TUI's tabs and the session on its screen, with each tab's model and that
// model's context window as the TUI has them loaded (it loads none
// itself), and tells attn when they change, and every beat whatever they
// are, by running attn hook opencode tabs, detached and never waited on:
// the TUI never waits on attn, and an attn that is missing or fails
// changes nothing here. With the TUI's tabs off, its tabs are the session
// on its screen alone, since OpenCode still lists the folder's saved ones.
// On its home screen, a TUI started with --session says which session it
// waits to begin, and in which folder, once OpenCode has told it. As the
// TUI closes, it says so. Each report names the TUI's pid: the TUI exits
// right after its closing report, often before attn hook opencode can see
// whose child it was.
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

// argSession is the session the TUI was started on, as --session X,
// --session=X or -s X gives it; "" for none.
function argSession(argv) {
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--session" || argv[i] === "-s") return argv[i + 1] || ""
    if (argv[i].startsWith("--session=")) return argv[i].slice("--session=".length)
  }
  return ""
}

export default {
  id: "attn",
  setup(ctx) {
    let said = ""
    let saidAt = 0
    const begins = argSession(process.argv)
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
    const tabsOn = () => typeof ctx.ui.tabs.enabled !== "function" || ctx.ui.tabs.enabled()
    const reading = () => {
      const route = ctx.ui.router.current()
      const screen = route && route.type === "session" ? route.sessionID : ""
      const tabs = tabsOn() ? ctx.ui.tabs.list() : screen ? [{ sessionID: screen, active: true }] : []
      const now = {
        tabs: tabs.map((tab) => ({
          sessionID: tab.sessionID,
          active: tab.active,
          busy: tab.busy,
          attention: tab.attention,
          ...modelOf(tab.sessionID),
        })),
        screen,
        version: ctx.app.version,
        pid: process.pid,
      }
      const folder = ctx.location && ctx.location.directory
      if (route && route.type === "home" && begins && folder) now.waiting = { session: begins, folder }
      return now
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
