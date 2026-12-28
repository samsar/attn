package claude

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hookfile"
)

// settingsHooks puts attn's hooks in Claude's user settings.
type settingsHooks struct{}

// In is settings.json in CLAUDE_CONFIG_DIR, else in ~/.claude. A host's
// sessions start in folders of their own, so a relative one there names no
// one place.
func (settingsHooks) In(p harness.Place) string {
	dir := p.Getenv(homeEnv)
	if dir == "" || (p.OnHost && !filepath.IsAbs(dir)) {
		dir = filepath.Join(p.UserHome, ".claude")
	}
	return filepath.Join(dir, "settings.json")
}

func (settingsHooks) Path(in string) string { return in }

func (settingsHooks) Put(s harness.Site) (harness.Edit, error) {
	if s.MakesHome && !s.Dry { // Claude makes it as it first runs, and may not have
		if err := os.MkdirAll(filepath.Dir(s.In), 0o700); err != nil {
			return harness.Edit{}, fmt.Errorf("make Claude's home: %w", err)
		}
	}
	e, err := hookfile.Put(s, hookfile.Without(SettingsHooks(s.Attn), s.Without), IsHookCommand)
	switch {
	case err != nil:
		return harness.Edit{}, err
	case !e.Changed:
		e.Did = "hooks already installed in " + s.In
		return e, nil
	}
	e.Did = fmt.Sprintf("installed hooks for %d events in %s", len(Hooks), s.In)
	if e.Backup != "" {
		e.Did += " (backed up to " + e.Backup + ")"
	}
	e.Next = "Running Claude sessions pick them up by themselves; attn uninstall hooks takes them out."
	e.Reports = "the hooks report to the attn home of each Claude session's environment"
	return e, nil
}

func (settingsHooks) Take(s harness.Site) (harness.Edit, error) {
	e, err := hookfile.Take(s, SettingsHooks(s.Attn), IsHookCommand)
	switch {
	case err != nil:
		return harness.Edit{}, err
	case e.Changed:
		e.Did = "removed attn's hooks from " + s.In
	default:
		e.Did = "no attn hooks in " + s.In
	}
	return e, nil
}

func (settingsHooks) Stand(s harness.Site) harness.Stand {
	doc, err := os.ReadFile(s.In)
	return harness.Stand{In: err == nil && hookfile.Runs(doc, SettingsHooks(s.Attn))}
}

// SettingsReport is what Claude's settings say of attn's hooks.
type SettingsReport struct {
	// Events lists the events that run one of attn's hooks, in file order.
	Events []string
	// Disabled: disableAllHooks turns every hook off.
	Disabled bool
}

// InspectSettings reads what doc, Claude's settings, says of attn's hooks.
func InspectSettings(doc []byte) (SettingsReport, error) {
	disabled, err := hookfile.IsTrue(doc, "disableAllHooks")
	if err != nil {
		return SettingsReport{}, err
	}
	events, err := hookfile.Events(doc, IsHookCommand)
	return SettingsReport{Events: events, Disabled: disabled}, err
}
