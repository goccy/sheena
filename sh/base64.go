package sh

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// Base64 encodes input to base64, or decodes it with -d. Encoded output is
// wrapped at 76 columns by default; -w N sets the wrap width (0 disables).
type base64Cmd struct{}

func (base64Cmd) Name() string { return "base64" }

func (base64Cmd) Run(ec *ExecContext) error {
	o, err := parseOpts(ec.Args[1:], "d", "w")
	if err != nil {
		return ec.Fail(2, "base64: %v\n", err)
	}
	wrap := 76
	if v, ok := o.vals['w']; ok {
		wrap, err = strconv.Atoi(v)
		if err != nil || wrap < 0 {
			return ec.Fail(1, "base64: invalid wrap size: '%s'\n", v)
		}
	}

	data, exit := gatherInput(ec, "base64", o.args)
	if exit != 0 {
		return Exit(exit)
	}

	if o.set['d'] {
		clean := strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(string(data))
		decoded, derr := base64.StdEncoding.DecodeString(clean)
		if derr != nil {
			return ec.Fail(1, "base64: invalid input\n")
		}
		fmt.Fprint(ec.Stdout, string(decoded))
		return nil
	}

	encoded := base64.StdEncoding.EncodeToString(data)
	if wrap == 0 {
		fmt.Fprintln(ec.Stdout, encoded)
		return nil
	}
	for i := 0; i < len(encoded); i += wrap {
		fmt.Fprintln(ec.Stdout, encoded[i:min(i+wrap, len(encoded))])
	}
	return nil
}

var Base64 Command = base64Cmd{}
