package sh

import (
	"fmt"
	"hash"
)

// runChecksum implements the shared body of the *sum commands: for each file
// operand (or stdin) it prints "<hex>  <name>".
func runChecksum(ec *ExecContext, cmd string, newHash func() hash.Hash) error {
	files := ec.Args[1:]
	if len(files) == 0 {
		data, err := readAll(ec)
		if err != nil {
			return ec.Fail(1, "%s: %v\n", cmd, err)
		}
		fmt.Fprintf(ec.Stdout, "%x  -\n", sum(newHash(), data))
		return nil
	}
	exit := 0
	for _, name := range files {
		data, err := ec.FS.ReadFile(ec.Resolve(name))
		if err != nil {
			ec.Errorf("%s: %s: %s\n", cmd, name, errMsg(err))
			exit = 1
			continue
		}
		fmt.Fprintf(ec.Stdout, "%x  %s\n", sum(newHash(), data), name)
	}
	return Exit(exit)
}

func sum(h hash.Hash, data []byte) []byte {
	h.Write(data)
	return h.Sum(nil)
}
