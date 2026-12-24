package platform

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
)

// A process's arguments and environment as the kernel keeps them from its
// start, which attn uses to move a user's session into its own tmux. Only
// this user's processes are read. Environment values are often secrets:
// callers compare and drop them, and never keep, log or show one.

// errNotProcArgs means a buffer isn't a KERN_PROCARGS2 record.
var errNotProcArgs = errors.New("not a process's arguments")

// appleKeys are the strings macOS keeps after a process's environment for
// its own startup (commpage, stack guard, executable hashes). A process
// scrubs the first few as it starts, leaving empty strings; one read at
// its very start still has them.
var appleKeys = map[string]bool{
	"executable_path": true, "pfz": true, "stack_guard": true, "malloc_entropy": true, "ptr_munge": true,
	"main_stack": true, "executable_file": true, "dyld_file": true, "executable_cdhash": true,
	"executable_boothash": true, "th_port": true, "arm64e_abi": true, "security_config": true,
}

// parseProcArgs parses macOS's KERN_PROCARGS2 record: argc (a native
// 32-bit int), the executable's path and alignment NULs, argc
// NUL-terminated arguments, then the environment up to the first empty
// string, the first appleKeys entry, or the end. The kernel omits the
// environment for Apple's own programs, so env is empty there.
func parseProcArgs(buf []byte) (argv, env []string, err error) {
	if len(buf) < 4 {
		return nil, nil, errNotProcArgs
	}
	argc := int(binary.NativeEndian.Uint32(buf))
	strs := buf[4:]
	end := bytes.IndexByte(strs, 0)
	if end < 0 {
		return nil, nil, errNotProcArgs
	}
	strs = bytes.TrimLeft(strs[end:], "\x00")
	for range argc {
		end := bytes.IndexByte(strs, 0)
		if end < 0 {
			return nil, nil, errNotProcArgs
		}
		argv = append(argv, string(strs[:end]))
		strs = strs[end+1:]
	}
	return argv, parseEnv(strs), nil
}

// parseEnv parses the environment that strs begins with.
func parseEnv(strs []byte) []string {
	var env []string
	for len(strs) > 0 {
		end := bytes.IndexByte(strs, 0)
		if end <= 0 {
			break
		}
		kv := string(strs[:end])
		if name, _, ok := strings.Cut(kv, "="); !ok || appleKeys[name] {
			break
		}
		env = append(env, kv)
		strs = strs[end+1:]
	}
	return env
}

// envPastTitle is the environment in a KERN_PROCARGS2 record whose arguments
// were overwritten by a title: it begins after the NULs that follow that.
func envPastTitle(buf []byte) []string {
	_, strs, _ := bytes.Cut(buf[min(4, len(buf)):], []byte{0})
	_, strs, _ = bytes.Cut(bytes.TrimLeft(strs, "\x00"), []byte{0})
	return parseEnv(bytes.TrimLeft(strs, "\x00"))
}

// lookup is the value env gives name, "" for none.
func lookup(env []string, name string) string {
	for _, kv := range env {
		if value, ok := strings.CutPrefix(kv, name+"="); ok {
			return value
		}
	}
	return ""
}

// overwritten reports whether argv is a title written over the real
// arguments. libuv's uv_set_process_title (run by node when a script sets
// process.title; Claude sets "claude") writes the title over the first
// argument and NULs over the rest, on macOS and Linux alike, leaving
// several arguments with all but the first empty. No real Claude command
// looks like that.
func overwritten(argv []string) bool {
	return len(argv) > 1 && !slices.ContainsFunc(argv[1:], func(a string) bool { return a != "" })
}

// splitNUL splits NUL-terminated strings, as in Linux's
// /proc/<pid>/cmdline and environ.
func splitNUL(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}
