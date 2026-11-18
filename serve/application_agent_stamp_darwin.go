package main

import "syscall"

func applicationAgentWritten(st *syscall.Stat_t) int64 { return st.Mtimespec.Nano() }
func applicationAgentChanged(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
