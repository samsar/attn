// Runs one of attn's plugin files, as OpenCode would, against a fake ctx:
//
//   node plugin-harness.mjs server <server.js> <events folder>
//   node plugin-harness.mjs tui <tui.js> <tabs fixture>
//
// The server's ctx streams the events of the folder, in their order of
// creation, then ends; the TUI's reads its tabs from the fixture, and,
// where the fixture has them, its sessions and the models it has loaded
// for each folder, noting each sync the plugin asks for. It cleans the
// plugin up, as OpenCode does as it unloads one, then prints what setup
// returned, how long it took, its own pid and the syncs asked for, and
// exits.
import { readFileSync, readdirSync } from "node:fs"
import path from "node:path"
import { pathToFileURL } from "node:url"

const [mode, file, fixture] = process.argv.slice(2)
const plugin = (await import(pathToFileURL(file).href)).default

let drained
const done = new Promise((resolve) => (drained = resolve))
let ctx
if (mode === "server") {
  const events = readdirSync(fixture)
    .map((name) => JSON.parse(readFileSync(path.join(fixture, name), "utf8")))
    .sort((a, b) => a.created - b.created)
  ctx = {
    event: {
      subscribe: ({ signal }) => ({
        async *[Symbol.asyncIterator]() {
          for (const event of events) {
            if (signal.aborted) return
            yield event
          }
          drained()
        },
      }),
    },
  }
} else {
  const tabs = JSON.parse(readFileSync(fixture, "utf8"))
  ctx = { ui: { tabs: { list: () => tabs.tabs }, router: { current: () => tabs.route } }, app: tabs.app }
  if (tabs.sessions) {
    const sync = (what) => async () => synced.push(what)
    ctx.data = {
      session: { get: (id) => tabs.sessions[id], sync: sync("session"), message: { sync: sync("message") } },
      location: { sync: sync("location"), model: { list: (location) => location && tabs.models[location.directory], sync: sync("model") } },
    }
  }
  drained()
}

const synced = []
const began = performance.now()
const cleanup = plugin.setup(ctx)
const took = performance.now() - began
await done
cleanup()
console.log(JSON.stringify({ id: plugin.id, returned: typeof cleanup, took, pid: process.pid, synced }))
