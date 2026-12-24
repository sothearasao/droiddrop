package ui

import (
	"os"
	"os/exec"
	"syscall"
)

// Explorer reads its command line in its own way, so it is written out here.
func showFile(cmd *exec.Cmd, p string) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer /select,"` + p + `"`}
}

// fromElsewhere marks a file as downloaded, so Windows checks programs before they run.
func fromElsewhere(p string) {
	os.WriteFile(p+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0o644)
}
