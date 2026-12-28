// xapian-check verifies the structure and cross-table consistency of a
// glass database (directory or single file), like libxapian's xapian-check.
//
//	usage: xapian-check [-v] DATABASE_DIRECTORY|SINGLE_FILE
//
//	exit status 0 when no errors were found, 1 otherwise.
// xapian-check 检查 glass 数据库（目录或单文件）的结构与跨表一致性，
// 与 libxapian 的 xapian-check 类似。
//
//	用法：xapian-check [-v] DATABASE_DIRECTORY|SINGLE_FILE
//
//	未发现错误时退出状态为 0，否则为 1。
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: bin/xapian-check.cc.
// 移植自 xapian-core 2.2.1：bin/xapian-check.cc。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package main

import (
	"fmt"
	"os"

	"github.com/unphp/go-xapian/glass"
)

func main() {
	verbose := false
	var path string
	for _, a := range os.Args[1:] {
		switch a {
		case "-v", "--verbose":
			verbose = true
		case "-h", "--help":
			fmt.Println("usage: xapian-check [-v] DATABASE_DIRECTORY|SINGLE_FILE")
			return
		default:
			path = a
		}
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "usage: xapian-check [-v] DATABASE_DIRECTORY|SINGLE_FILE")
		os.Exit(2)
	}
	n, err := glass.Check(path, &glass.CheckOptions{Verbose: verbose, Out: os.Stdout})
	if err != nil {
		fmt.Fprintf(os.Stderr, "xapian-check: %v\n", err)
		os.Exit(2)
	}
	if n > 0 {
		os.Exit(1)
	}
}
