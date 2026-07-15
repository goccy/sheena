package sh

// Zcat decompresses gzip data from each file operand (or stdin) to stdout.
type zcatCmd struct{}

func (zcatCmd) Name() string { return "zcat" }

func (zcatCmd) Run(ec *ExecContext) error {
	data, exit := gatherInput(ec, "zcat", ec.Args[1:])
	if exit != 0 {
		return Exit(exit)
	}
	out, err := gzDecompress(data)
	if err != nil {
		return ec.Fail(1, "zcat: %v\n", err)
	}
	if writeAll(ec.Stdout, out) != nil {
		return Exit(1)
	}
	return nil
}

var Zcat Command = zcatCmd{}
