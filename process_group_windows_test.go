package clank_test

import "os/exec"

func ownGroup(*exec.Cmd)       {}
func interruptGroup(*exec.Cmd) {}
