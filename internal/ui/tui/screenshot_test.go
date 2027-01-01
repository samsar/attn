package tui

import (
	"flag"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

var screenshots = flag.String("screenshots", "", "write the README's screenshots into this directory (make screenshots)")

// TestScreenshots renders the README's screenshots, with -screenshots
// naming where: the board's fixture (readmeBoard) in each screen the README
// shows, 120 columns wide, in the dark scheme, drawn as Ghostty draws it.
// All are in the zen view but show-more, which is there to show the full one. A
// screen is the shortest that keeps the full header (24 rows), or as tall
// as its content. The last is three of them on a phone, side by side.
func TestScreenshots(t *testing.T) {
	if *screenshots == "" {
		t.Skip("make screenshots renders them")
	}
	const w = 120
	selectRace := func(m Model) Model {
		m.col, m.rows[0] = 0, 1
		m.track()
		return m
	}
	shots := []struct {
		name string
		h    int
		make func(t *testing.T, h int) Model
	}{
		{"board", 32, func(t *testing.T, h int) Model {
			m, _ := zenModel(t, readmeBoard(t), w, h)
			return selectRace(m)
		}},
		{"show-more", 36, func(t *testing.T, h int) Model {
			m, _ := apiModel(t, readmeBoard(t), w, h)
			return selectRace(m)
		}},
		{"agents", 24, func(t *testing.T, h int) Model {
			m, _ := zenModel(t, readmeBoard(t), w, h)
			return switchBy(t, m, "2")
		}},
		{"chief", 38, func(t *testing.T, h int) Model {
			m, _ := tasksModel(t, readmeTasks(), w, h, readmeChief)
			return m
		}},
		{"details", 32, func(t *testing.T, h int) Model {
			m, _ := finishedOn(t, readmeFinished(t), w, h, finishedFacts())
			return m
		}},
		{"search", 24, func(t *testing.T, h int) Model {
			m, api := saidModel(t, w, h)
			found := api.found.Conversations
			found[0].Said[0].Line = strings.TrimSuffix(found[0].Said[0].Line, ": 文字化け")
			found[0].AgentTitle = finishedTitle
			found[1].Harness, found[1].AgentTitle, found[1].Agent = model.HarnessCodex, "", ""
			found[3].Host, found[3].Resume = "box", nil
			found[4].Title = "house style, the short version"
			return switchBy(t, typeText(t, m, "comma"), "enter")
		}},
		{"library", 24, func(t *testing.T, h int) Model {
			m, _ := libraryModel(t, readmeLibrary(t), w, h)
			return m
		}},
		{"setup", 30, func(t *testing.T, h int) Model {
			m, api := setupModel(t, &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found()}, w, h)
			return fetched(t, m, api)
		}},
		{"hosts", 24, func(t *testing.T, h int) Model {
			m, api := apiModel(t, readmeBoard(t), w, h)
			local, hosts := readmeHosts()
			api.mu.Lock()
			api.local, api.hosts, api.view = &local, hosts, model.ViewZen
			api.f.Status.Claude.Version, api.f.Status.Hooks.Installed = "2.1.304", true
			cols := api.f.Board.Columns
			cols[0].Rows[0].Host, cols[1].Rows[0].Host, cols[1].Rows[1].Host, cols[2].Rows[0].Host = "box", "box", "gpu", "lab"
			api.mu.Unlock()
			m = run(t, m, m.fetchCmd())
			m.homeDir = pickerHome
			return onHost(t, switchBy(t, m, "3"), "box")
		}},
		{"archived", 24, func(t *testing.T, h int) Model {
			m, api := zenModel(t, readmeBoard(t), w, h)
			api.archived = archivedAgents()
			// Not the board's "token refresh, safely" under its old title.
			api.archived[0].Title = "rotate the signing keys"
			m, cmd := pressCmd(t, m, "a")
			return settle(t, m, cmd)
		}},
	}
	painter := newShotPainter(t)
	shot := func(t *testing.T, m Model, view model.View, w, h int) *image.RGBA {
		m.pal = darkPalette()
		m.view = view
		m = send(t, m, tea.WindowSizeMsg{Width: w, Height: h})
		return painter.paint(emulate(m.View().Content, w, h), w, h, m.pal.text)
	}
	for _, s := range shots {
		t.Run(s.name, func(t *testing.T) {
			view := model.ViewZen
			if s.name == "show-more" {
				view = model.ViewFull
			}
			writePNG(t, filepath.Join(*screenshots, s.name+".png"), shot(t, s.make(t, s.h), view, w, s.h))
		})
	}
	t.Run("phone", func(t *testing.T) {
		const h = 40
		board, _ := zenModel(t, readmeFinished(t), phoneW, h)
		chief, _ := tasksModel(t, readmeTasks(), phoneW, h, readmeChief)
		page, _ := finishedOn(t, readmeFinished(t), phoneW, h, finishedFacts())
		writePNG(t, filepath.Join(*screenshots, "phone.png"), sideBySide(
			shot(t, selectRace(board), model.ViewZen, phoneW, h), shot(t, chief, model.ViewZen, phoneW, h), shot(t, page, model.ViewZen, phoneW, h)))
	})
}

// sideBySide is the images in a row on the screenshots' background, a rule
// between each two.
func sideBySide(imgs ...*image.RGBA) *image.RGBA {
	const rule = 6
	size := image.Pt(-rule, 0)
	for _, img := range imgs {
		size.X += img.Bounds().Dx() + rule
		size.Y = max(size.Y, img.Bounds().Dy())
	}
	all := image.NewRGBA(image.Rectangle{Max: size})
	fill(all, all.Bounds(), hex("#2b3341"))
	x := 0
	for _, img := range imgs {
		fill(all, image.Rect(x, 0, x+img.Bounds().Dx(), size.Y), shotBackground)
		draw.Draw(all, img.Bounds().Add(image.Pt(x, 0)), img, image.Point{}, draw.Src)
		x += img.Bounds().Dx() + rule
	}
	return all
}

// readmeBoard is cardFixture, "token refresh, safely" asking to push, with
// agents of each harness and what is used of a Codex plan beside Claude's.
func readmeBoard(t *testing.T) fixture {
	t.Helper()
	f := cardFixture(t)
	for _, h := range []struct {
		col, row        int
		id, name, model string
	}{
		{0, 2, model.HarnessCodex, "Codex", "gpt-5.5-codex"},
		{1, 1, model.HarnessOpenCode, "OpenCode", ""},
		{2, 1, model.HarnessCodex, "Codex", "gpt-5.5-codex"},
		{3, 1, model.HarnessAntigravity, "Antigravity", ""},
	} {
		a := &f.Board.Columns[h.col].Rows[h.row]
		a.Harness, a.Model = h.id, h.model
		f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: h.id, Name: h.name})
	}
	home := &f.Board.Columns[1].Rows[2]
	home.Title, home.Folder = "tidy the dotfiles", "dotfiles"
	f.Usage.Accounts = append(f.Usage.Accounts, account(model.HarnessCodex, window(22, testNow.Add(3*time.Hour)), window(48, testNow.Add(4*24*time.Hour))))
	return f
}

// finishedTitle is the agent whose finished turn finishedFacts tells of.
const finishedTitle = "trailing commas in lists"

// readmeFinished is readmeBoard with that agent in place of "token refresh,
// safely", its turn done.
func readmeFinished(t *testing.T) fixture {
	t.Helper()
	f := readmeBoard(t)
	a := &f.Board.Columns[0].Rows[1]
	a.Title, a.Because, a.Detail, a.Pending = finishedTitle, model.BecauseTurnDone, "turn done", nil
	a.Display = model.DisplayFor(a.State, a.Because)
	return f
}

// readmeTasks is tasksFixture less what only the tests need: titles in
// another script, and more ended tasks than a glance takes in.
func readmeTasks() model.Tasks {
	ts := tasksFixture()
	ts.Requests[0].Text = "make the import page load faster, and write the changelog"
	ts.Requests[0].Tasks[0].Title = "speed up the import page"
	ts.Requests[4].Tasks = ts.Requests[4].Tasks[:1]
	return ts
}

// readmeChief has the chief ask one thing, with an answer to pick.
func readmeChief(api *fakeAPI) {
	api.chief = sayingChief(false)
	api.chief.Says, api.chief.News = api.chief.Says[:1], nil
}

// readmeLibrary is libraryFiles without the file attn can't read whole and the
// one without a title.
func readmeLibrary(t *testing.T) string {
	t.Helper()
	home := linkless(t, libraryFiles(t))
	dir := filepath.Join(home, ".attn", "library")
	for _, f := range []string{"rules/everything.md", "rules/no-heading.md", "workflows/status-update.md"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	for at, text := range map[string]string{
		"rules/tests.md":            "# Tests\n\nThey come with the change they are for, and fail without it.",
		"workflows/release.md":      "# Release\n\nRun every check, write what changed in plain words, then tag it.",
		"notes/reviewing-agents.md": "# Reviewing agents\n\nRead the tests first: they say what the agent took the task to be.",
	} {
		putFile(t, filepath.Join(dir, at), text, testNow.Add(-time.Duration(len(at))*time.Hour))
	}
	return home
}

// readmeHosts is this Mac and five Linux hosts, all connected but lab:
// someHosts with the failures taken out.
func readmeHosts() (model.Host, []model.Host) {
	local, all := someHosts()
	byName := map[string]model.Host{}
	for _, h := range all {
		byName[h.Name] = h
	}
	box, gpu, edge, vm, lab := byName["box"], byName["ci"], byName["edge"], byName["vm"], byName["lab"]
	box.Gap = nil
	gpuNode := *gpu.Node
	gpuNode.ID, gpuNode.Machine = "n-gpu", "gpu"
	gpu.Name, gpu.SSH, gpu.Home, gpu.Node, gpu.Harnesses = "gpu", "ml@gpu.example", "/home/ml", &gpuNode, box.Harnesses
	edgeNode := *edge.Node
	edgeNode.Version, edgeNode.Commit = box.Node.Version, box.Node.Commit
	edge.State, edge.Why, edge.Upgrade, edge.Since = model.HostConnected, "", nil, testNow.Add(-5*time.Hour)
	edge.Node, edge.Harnesses = &edgeNode, box.Harnesses
	vm.Harnesses = box.Harnesses
	lab.Since = testNow.Add(-40 * time.Minute)
	return local, []model.Host{box, gpu, edge, vm, lab}
}
