package sh

import "crypto/sha256"

// Sha256sum prints the SHA-256 checksum of each file operand or of stdin.
type sha256sumCmd struct{}

func (sha256sumCmd) Name() string { return "sha256sum" }

func (sha256sumCmd) Run(ec *ExecContext) error { return runChecksum(ec, "sha256sum", sha256.New) }

var Sha256sum Command = sha256sumCmd{}
