package opencode

import (
	"fmt"

	"github.com/samsar/attn/internal/harness"
)

// pluginHooks puts attn's plugin in OpenCode's config folder.
type pluginHooks struct{}

func (pluginHooks) In(p harness.Place) string { return ConfigDir(p.Getenv, p.UserHome) }

func (pluginHooks) Path(in string) string { return PluginDir(in) }

// Put writes the plugin. On this Mac a folder holding files attn didn't write
// is refused (ErrNotAttns).
func (pluginHooks) Put(s harness.Site) (harness.Edit, error) {
	if s.OnHost {
		state, changed, err := PutPlugin(s.In, s.Attn)
		return harness.Edit{Changed: changed, Theirs: err == nil && state != PluginCurrent}, err
	}
	files, err := PluginFiles(s.Attn)
	if err != nil {
		return harness.Edit{}, err
	}
	if s.Dry {
		state, err := InspectPlugin(s.In, files)
		if err == nil && state == PluginForeign {
			err = fmt.Errorf("%s %w: attn leaves it as it is", PluginDir(s.In), ErrNotAttns)
		}
		return harness.Edit{Changed: err == nil && state != PluginCurrent}, err
	}
	changed, err := InstallPlugin(s.In, files)
	switch {
	case err != nil:
		return harness.Edit{}, err
	case !changed:
		return harness.Edit{Did: "its plugin already installed in " + PluginDir(s.In)}, nil
	}
	return harness.Edit{
		Changed: true, Did: "installed its plugin in " + PluginDir(s.In),
		Next:    "OpenCode's server loads it at once, each OpenCode TUI at its next start; attn uninstall hooks takes it out.",
		Reports: "its plugin in OpenCode reports to the attn home of OpenCode's environment",
	}, nil
}

func (h pluginHooks) Take(s harness.Site) (harness.Edit, error) {
	if s.OnHost && !h.Stand(s).In {
		return harness.Edit{}, nil // another's has replaced it since
	}
	removed, err := UninstallPlugin(s.In)
	if err != nil || !removed {
		return harness.Edit{Changed: removed}, err
	}
	return harness.Edit{Changed: true, Did: "removed its plugin from " + PluginDir(s.In)}, nil
}

func (pluginHooks) Stand(s harness.Site) harness.Stand {
	return harness.Stand{In: PluginRuns(s.In, s.Attn)}
}
