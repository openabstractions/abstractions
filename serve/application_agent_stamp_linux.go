package main

import "syscall"

func applicationAgentWritten(st *syscall.Stat_t) int64 { return st.Mtim.Nano() }
func applicationAgentChanged(st *syscall.Stat_t) int64 { return st.Ctim.Nano() }
