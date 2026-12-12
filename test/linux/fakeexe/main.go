// Command fakeexe stands in for exe.dev's CLI in the end-to-end tests: the
// container's sshd runs it for the user exe as its ForceCommand, so ssh
// exe.dev <verb> --json reaches it. It keeps its VMs in vms.json beside it
// in its home, appends each command line to calls.log, and answers ls,
// new, pause, resume and rm with JSON shaped as exe.dev's are, a failure
// as a JSON error and exit 1. A VM new makes is reached as the next user
// of the pool vms.json names.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// vm is a VM as ls --json says it, and the tags ls --group=tag groups by,
// each labelled #<tag>, as exe.dev labels them.
type vm struct {
	Name    string   `json:"vm_name"`
	Status  string   `json:"status"`
	Type    string   `json:"type"`
	SSHDest string   `json:"ssh_dest"`
	Region  string   `json:"region"`
	Tags    []string `json:"-"`
}

// state is vms.json: the VMs, their tags apart, and the destinations a new
// VM takes, in order.
type state struct {
	VMs  []vm                `json:"vms"`
	Tags map[string][]string `json:"tags"`
	Pool []string            `json:"pool"`
}

type group struct {
	Label   string   `json:"label"`
	VMNames []string `json:"vm_names"`
}

// failure is a command exe.dev refuses: its exit status, and its answer, a
// JSON error.
type failure struct {
	code int
	why  string
}

func (f *failure) Error() string { return f.why }

func main() {
	if err := run(); err != nil {
		code := 2
		if f, ok := errors.AsType[*failure](err); ok {
			code = f.code
			fmt.Printf("{\"error\":%q}\n", f.why)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
}

// run answers the command line ssh hands it, keeping its VMs.
func run() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	line := os.Getenv("SSH_ORIGINAL_COMMAND")
	f, err := os.OpenFile(filepath.Join(home, "calls.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, line)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	path := filepath.Join(home, "vms.json")
	var s state
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		return fmt.Errorf("vms.json: %w", err)
	}
	answer, changed, err := s.do(strings.Fields(line))
	if err != nil {
		return err
	}
	if changed {
		out, err := json.Marshal(s)
		if err == nil {
			err = os.WriteFile(path, out, 0o600)
		}
		if err != nil {
			return fmt.Errorf("vms.json: %w", err)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(answer)
}

// do answers words, a command line, and says whether it changed s.
func (s *state) do(words []string) (any, bool, error) {
	if len(words) == 0 {
		return nil, false, &failure{1, "no command"}
	}
	verb, flags, args := words[0], map[string]string{}, []string(nil)
	for _, w := range words[1:] {
		if name, ok := strings.CutPrefix(w, "--"); ok {
			k, v, _ := strings.Cut(name, "=")
			flags[k] = v
			continue
		}
		args = append(args, w)
	}
	switch verb {
	case "ls":
		return s.ls(flags, args), false, nil
	case "new":
		answer, err := s.make(flags)
		return answer, err == nil, err
	case "pause", "resume", "rm":
		answer, err := s.change(verb, args)
		return answer, err == nil, err
	}
	return nil, false, &failure{1, "no command " + verb}
}

func (s *state) ls(flags map[string]string, args []string) any {
	vms := s.VMs
	if len(args) == 1 {
		vms = slices.DeleteFunc(slices.Clone(vms), func(v vm) bool { return v.Name != args[0] })
	}
	if vms == nil {
		vms = []vm{}
	}
	if flags["group"] != "tag" {
		return map[string]any{"vms": vms}
	}
	groups := []group{}
	untagged := group{Label: "Untagged"}
	for _, v := range vms {
		if len(s.Tags[v.Name]) == 0 {
			untagged.VMNames = append(untagged.VMNames, v.Name)
		}
		for _, tag := range s.Tags[v.Name] {
			label := "#" + tag
			i := slices.IndexFunc(groups, func(g group) bool { return g.Label == label })
			if i < 0 {
				groups, i = append(groups, group{Label: label}), len(groups)
			}
			groups[i].VMNames = append(groups[i].VMNames, v.Name)
		}
	}
	if len(untagged.VMNames) > 0 {
		groups = append(groups, untagged)
	}
	return map[string]any{"group_by": "tag", "groups": groups, "vms": vms}
}

func (s *state) make(flags map[string]string) (any, error) {
	name := flags["name"]
	if len(s.Pool) == 0 {
		return nil, &failure{1, "no more VMs on this plan"}
	}
	kind := "dedicated"
	if _, ok := flags["standalone"]; ok {
		kind = "standalone"
	}
	s.VMs = append(s.VMs, vm{Name: name, Status: "running", Type: kind, SSHDest: s.Pool[0], Region: "e2e"})
	s.Pool = s.Pool[1:]
	if s.Tags == nil {
		s.Tags = map[string][]string{}
	}
	s.Tags[name] = []string{flags["tag"]}
	return map[string]string{"vm_name": name}, nil
}

func (s *state) change(verb string, args []string) (any, error) {
	i := -1
	if len(args) == 1 {
		i = slices.IndexFunc(s.VMs, func(v vm) bool { return v.Name == args[0] })
	}
	if i < 0 {
		return nil, &failure{1, "vm not found"}
	}
	switch verb {
	case "pause":
		s.VMs[i].Status = "paused"
	case "resume":
		s.VMs[i].Status = "running"
	default:
		s.VMs = slices.Delete(s.VMs, i, i+1)
	}
	return map[string]string{"vm_name": args[0], "status": "ok"}, nil
}
