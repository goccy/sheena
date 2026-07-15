package sh

import "crypto/sha1"

// Sha1sum prints the SHA-1 checksum of each file operand or of stdin.
type sha1sumCmd struct{}

func (sha1sumCmd) Name() string { return "sha1sum" }

func (sha1sumCmd) Run(ec *ExecContext) error { return runChecksum(ec, "sha1sum", sha1.New) }

var Sha1sum Command = sha1sumCmd{}
