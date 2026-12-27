// Command xapian-remoteserver serves a pure-Go Xapian database to remote
// clients.  By default it speaks this package's own net/rpc protocol (the
// server side of OpenRemoteTCP and OpenRemoteProg).  With -xapian it speaks
// Xapian's own remote protocol (version 47), so native Xapian clients
// (Xapian::Remote::open, xapian-tcpsrv clients) and OpenRemoteXapian can use
// it; this mode is the counterpart of xapian-progsrv / xapian-tcpsrv.
//
// Usage:
//
//	xapian-remoteserver -db /path/to/db              # one client over stdio (net/rpc)
//	xapian-remoteserver -db /path/to/db -tcp :12345  # TCP server (net/rpc)
//	xapian-remoteserver -db /path/to/db -xapian                       # stdio, Xapian protocol
//	xapian-remoteserver -db /path/to/db -xapian -tcp :12345           # TCP, Xapian protocol
//	xapian-remoteserver -db /path/to/db -xapian -tcp :12345 -writable # accept remote writes
// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Ported from xapian-core 2.2.1: bin/xapian-tcpsrv.cc / net/remotetcpserver.cc.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package main

import (
	"flag"
	"fmt"
	"net"
	"os"

	xapian "github.com/unphp/go-xapian"
)

func main() {
	dbPath := flag.String("db", "", "path to the pure-Go database to serve (required)")
	tcpAddr := flag.String("tcp", "", "TCP address to listen on, e.g. 127.0.0.1:12345; if empty, serve one client over stdin/stdout")
	xapianProto := flag.Bool("xapian", false, "speak Xapian's remote protocol (xapian-progsrv/tcpsrv compatible) instead of net/rpc")
	writable := flag.Bool("writable", false, "with -xapian: open the database writable and accept remote writes")
	flag.Parse()

	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, "xapian-remoteserver: -db is required")
		flag.Usage()
		os.Exit(2)
	}
	var db *xapian.Database
	var err error
	if *writable {
		db, err = xapian.OpenWritable(*dbPath)
	} else {
		db, err = xapian.Open(*dbPath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "xapian-remoteserver: open %q: %v\n", *dbPath, err)
		os.Exit(1)
	}
	defer db.Close()

	if *xapianProto {
		if *tcpAddr == "" {
			if err := xapian.ServeXapianWireStdio(db); err != nil {
				fmt.Fprintf(os.Stderr, "xapian-remoteserver: %v\n", err)
				os.Exit(1)
			}
			return
		}
		if err := xapian.ListenXapianWire(db, *tcpAddr); err != nil {
			fmt.Fprintf(os.Stderr, "xapian-remoteserver: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *tcpAddr == "" {
		if err := xapian.ServeRemoteStdio(db); err != nil {
			fmt.Fprintf(os.Stderr, "xapian-remoteserver: %v\n", err)
			os.Exit(1)
		}
		return
	}

	ln, err := net.Listen("tcp", *tcpAddr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "xapian-remoteserver: listen %q: %v\n", *tcpAddr, err)
		os.Exit(1)
	}
	defer ln.Close()
	fmt.Fprintf(os.Stderr, "xapian-remoteserver: serving %q on %s\n", *dbPath, ln.Addr())
	for {
		conn, err := ln.Accept()
		if err != nil {
			fmt.Fprintf(os.Stderr, "xapian-remoteserver: accept: %v\n", err)
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			if err := xapian.ServeRemote(db, c); err != nil {
				fmt.Fprintf(os.Stderr, "xapian-remoteserver: serve %s: %v\n", c.RemoteAddr(), err)
			}
		}(conn)
	}
}
