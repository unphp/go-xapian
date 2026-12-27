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
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: bin/xapian-replicate-server.cc.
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
