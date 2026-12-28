// Command xapian-replicate-server serves glass databases for replication to
// Xapian replicas using libxapian's replication protocol (version 1.0), the
// same protocol as xapian-replicate-server.  Native `xapian-replicate` and
// this package's Replica client can both synchronise from it.
//
// The database parent directory holds one sub-directory per database; a
// client selects the database by name.  Databases must have been written
// with changesets retained (XAPIAN_MAX_CHANGESETS / SetMaxChangesets) for
// incremental replication; otherwise every synchronisation is a full copy.
//
// Usage:
//
//	xapian-replicate-server -db /path/to/parent            # stdio, one client
//	xapian-replicate-server -parent /path/to/parent -tcp :12345
// xapian-replicate-server 命令使用 libxapian 的复制协议（1.0 版）为 Xapian
// 副本提供 glass 数据库复制服务，所用的协议与 xapian-replicate-server 相同。
// 原生 `xapian-replicate` 与本包的 Replica 客户端都可以从它同步。
//
// 数据库父目录中每个数据库占一个子目录；客户端按名称选择数据库。要支持增量
// 复制，数据库写入时必须保留变更集（XAPIAN_MAX_CHANGESETS /
// SetMaxChangesets）；否则每次同步都是完整复制。
//
// 用法：
//
//	xapian-replicate-server -db /path/to/parent            # 通过 stdio 服务单个客户端
//	xapian-replicate-server -parent /path/to/parent -tcp :12345
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: bin/xapian-replicate-server.cc.
// 移植自 xapian-core 2.2.1：bin/xapian-replicate-server.cc。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/unphp/go-xapian/glass"
)

func main() {
	parent := flag.String("parent", "", "database parent directory (required)")
	tcpAddr := flag.String("tcp", "", "TCP address to listen on, e.g. 127.0.0.1:12345; if empty serve one client over stdin/stdout")
	flag.Parse()
	if *parent == "" {
		fmt.Fprintln(os.Stderr, "xapian-replicate-server: -parent is required")
		flag.Usage()
		os.Exit(2)
	}
	if *tcpAddr == "" {
		if err := glass.ServeReplication(*parent, stdioConn{}); err != nil {
			fmt.Fprintf(os.Stderr, "xapian-replicate-server: %v\n", err)
			os.Exit(1)
		}
		return
	}
	ln, err := net.Listen("tcp", *tcpAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "xapian-replicate-server: listen %q: %v\n", *tcpAddr, err)
		os.Exit(1)
	}
	defer ln.Close()
	fmt.Fprintf(os.Stderr, "xapian-replicate-server: serving %q on %s\n", *parent, ln.Addr())
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			if err := glass.ServeReplication(*parent, c); err != nil {
				fmt.Fprintf(os.Stderr, "xapian-replicate-server: serve %s: %v\n", c.RemoteAddr(), err)
			}
		}(conn)
	}
}

// stdioConn adapts stdin/stdout to net.Conn for ServeReplication.
// stdioConn 将 stdin/stdout 适配为 net.Conn，供 ServeReplication 使用。
type stdioConn struct{}

func (stdioConn) Read(b []byte) (int, error)         { return os.Stdin.Read(b) }
func (stdioConn) Write(b []byte) (int, error)        { return os.Stdout.Write(b) }
func (stdioConn) Close() error                       { return nil }
func (stdioConn) LocalAddr() net.Addr                { return stdioAddr{} }
func (stdioConn) RemoteAddr() net.Addr               { return stdioAddr{} }
func (stdioConn) SetDeadline(t time.Time) error      { return nil }
func (stdioConn) SetReadDeadline(t time.Time) error  { return nil }
func (stdioConn) SetWriteDeadline(t time.Time) error { return nil }

type stdioAddr struct{}

func (stdioAddr) Network() string { return "stdio" }
func (stdioAddr) String() string  { return "stdio" }
