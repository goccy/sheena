package sh

import (
	"fmt"
	"strings"
)

// opts is the result of parsing a command's short options.
type opts struct {
	set  map[byte]bool   // boolean flags that were present
	vals map[byte]string // value flags and their arguments
	args []string        // operands after the options
}

// parseOpts parses short options in the common Unix style. Letters listed in
// bools are boolean flags; letters listed in valFlags take an argument, given
// either attached (-n5) or as the next word (-n 5). Boolean flags may be
// clustered (-rf). A literal "--" terminates option parsing, and the first
// non-option word stops it (options must precede operands).
func parseOpts(args []string, bools, valFlags string) (opts, error) {
	o := opts{set: map[byte]bool{}, vals: map[byte]string{}}
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if len(a) < 2 || a[0] != '-' {
			break
		}
		j := 1
		for j < len(a) {
			c := a[j]
			switch {
			case strings.IndexByte(valFlags, c) >= 0:
				val := a[j+1:]
				if val == "" {
					i++
					if i >= len(args) {
						return o, fmt.Errorf("option requires an argument -- '%c'", c)
					}
					val = args[i]
				}
				o.vals[c] = val
				j = len(a)
			case strings.IndexByte(bools, c) >= 0:
				o.set[c] = true
				j++
			default:
				return o, fmt.Errorf("invalid option -- '%c'", c)
			}
		}
	}
	o.args = args[i:]
	return o, nil
}
