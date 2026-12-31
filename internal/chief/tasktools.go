package chief

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// An agent the chief starts writes its own card, through an attn mcp its session
// alone has, beside the person's own servers. attn writes what starts it in a
// file for each task, which the agent's arguments name: they are kept with its
// run, so every start of it has the tool. A task ended can be brought back, so
// the files stay.

const (
	// taskServer is that attn mcp's name in the session, which can't be one of the
	// person's own (attn).
	taskServer = "attn-task"
	// taskTool is the one tool of it that the harness doesn't ask about.
	taskTool = "card"
	// taskFile ends a task's file, after its id.
	taskFile = ".json"
)

// TaskTools writes what gives the agent of task id its card, on harness on, and
// returns the arguments that have its session take it: none on a harness whose
// sessions can't.
func (d *Desk) TaskTools(on, id string) ([]string, error) {
	h, ok := d.opts.Harness(on)
	if !ok {
		return nil, nil
	}
	tools, ok := h.(harness.SessionTools)
	if !ok {
		return nil, nil
	}
	dir := d.opts.Home.ChiefTasks()
	path := filepath.Join(dir, id+taskFile)
	b, args, err := tools.SessionTools(taskServer, d.taskMCP(id), path, []string{taskTool})
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	if err := writeFile(path, b); err != nil {
		return nil, err
	}
	return args, nil
}

// taskMCP is the attn mcp of task id's agent.
func (d *Desk) taskMCP(id string) harness.Command {
	return harness.Command{Argv: []string{d.opts.Attn, "mcp", "--as", model.TaskActor + id}, Env: []string{"ATTN_HOME=" + d.opts.Home.Path}}
}

// RenewTaskTools has every task's file name this attn, which may not be where the
// one that wrote it was: an agent started again starts its attn mcp from it.
func (d *Desk) RenewTaskTools() error {
	files, err := os.ReadDir(d.opts.Home.ChiefTasks())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the chief's tasks' files: %w", err)
	}
	h, ok := d.opts.Harness(model.HarnessClaude) // the one a task's agent runs on
	tools, can := h.(harness.SessionTools)
	if !ok || !can {
		return nil
	}
	var errs []error
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), taskFile)
		if !ok || strings.HasPrefix(id, ".") || !f.Type().IsRegular() {
			continue
		}
		path := filepath.Join(d.opts.Home.ChiefTasks(), f.Name())
		b, _, err := tools.SessionTools(taskServer, d.taskMCP(id), path, []string{taskTool})
		if err != nil {
			return err
		}
		if was, err := os.ReadFile(path); err == nil && bytes.Equal(was, b) {
			continue
		}
		errs = append(errs, writeFile(path, b))
	}
	return errors.Join(errs...)
}
