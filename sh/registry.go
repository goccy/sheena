package sh

import "sort"

// Registry maps command names to their implementations. The bash engine looks
// commands up here and never falls back to the host PATH.
type Registry struct {
	cmds map[string]Command
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{cmds: map[string]Command{}}
}

// Register adds commands, keyed by Name(). A later registration with the same
// name replaces an earlier one. A nil command is skipped, so a stray nil in a
// caller's allow-list does not panic sandbox construction.
func (r *Registry) Register(cmds ...Command) {
	for _, c := range cmds {
		if c == nil {
			continue
		}
		r.cmds[c.Name()] = c
	}
}

// Lookup returns the command registered under name.
func (r *Registry) Lookup(name string) (Command, bool) {
	c, ok := r.cmds[name]
	return c, ok
}

// Names returns the registered command names, sorted.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.cmds))
	for n := range r.cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Core returns the built-in command set.
func Core() []Command {
	return []Command{
		// File operations and search.
		Cat,
		Ls,
		Mkdir,
		Rm,
		Cp,
		Mv,
		Head,
		Tail,
		Wc,
		Grep,
		Find,
		// Text processing.
		Sort,
		Cut,
		Tr,
		Uniq,
		Rev,
		Tac,
		Nl,
		Seq,
		Tee,
		Base64,
		Basename,
		Dirname,
		Sed,
		Diff,
		Csv,
		// Network.
		Curl,
		// Checksums.
		Md5sum,
		Sha1sum,
		Sha256sum,
		// Compression and archives.
		Gzip,
		Gunzip,
		Zcat,
		Tar,
	}
}
