//go:build !windows

package ui

import "os/exec"

func showFile(*exec.Cmd, string) {}

func fromElsewhere(string) {}
