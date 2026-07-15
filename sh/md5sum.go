package sh

import "crypto/md5"

// Md5sum prints the MD5 checksum of each file operand or of stdin.
type md5sumCmd struct{}

func (md5sumCmd) Name() string { return "md5sum" }

func (md5sumCmd) Run(ec *ExecContext) error { return runChecksum(ec, "md5sum", md5.New) }

var Md5sum Command = md5sumCmd{}
