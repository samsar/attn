package tui

import (
	"flag"
	"path/filepath"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

var screenshots = flag.String("screenshots", "", "write the README's screenshots into this directory (make screenshots)")

// TestScreenshots renders the README's screenshots, with -screenshots
// naming where: the board's fixture (cardFixture, from mixed.json, with
// "token refresh, safely" asking to push) in each screen the README shows,
// 120 columns wide, in the dark scheme, drawn as Ghostty draws it. A
// screen is the shortest that keeps the full header (24 rows), or as tall
// as its content.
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
			m, _ := zenModel(t, cardFixture(t), w, h)
			return selectRace(m)
		}},
		{"show-more", 36, func(t *testing.T, h int) Model {
			m, _ := apiModel(t, cardFixture(t), w, h)
			return selectRace(m)
		}},
		{"agents", 24, func(t *testing.T, h int) Model {
			m, _ := zenModel(t, cardFixture(t), w, h)
			return switchBy(t, m, "2")
		}},
		{"hosts", 24, func(t *testing.T, h int) Model {
			m, api := apiModel(t, cardFixture(t), w, h)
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
			m, api := zenModel(t, cardFixture(t), w, h)
			api.archived = archivedAgents()
			// Not the board's "token refresh, safely" under its old title.
			api.archived[0].Title = "rotate the signing keys"
			m, cmd := pressCmd(t, m, "a")
			return settle(t, m, cmd)
		}},
	}
	painter := newShotPainter(t)
	for _, s := range shots {
		t.Run(s.name, func(t *testing.T) {
			m := s.make(t, s.h)
			m.pal = darkPalette()
			m = send(t, m, tea.WindowSizeMsg{Width: w, Height: s.h})
			img := painter.paint(emulate(m.View().Content, w, s.h), w, s.h, m.pal.text)
			writePNG(t, filepath.Join(*screenshots, s.name+".png"), img)
		})
	}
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
