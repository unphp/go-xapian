// Command xapian-replicate keeps a replica of a glass database in step with
// a replication server (xapian-replicate-server, this package's or
// libxapian's), using libxapian's replication protocol.  Its options match
// the native xapian-replicate tool.
//
// Usage:
//
//	xapian-replicate -h HOST -p PORT [OPTIONS] REPLICA_DIRECTORY
//
// The replica directory gets two database slots (replica_0/replica_1) and an
// XAPIANDB stub naming the live one; open the directory with Xapian
// (Xapian::Database("dir")) or OpenGlass to search the replica.
// xapian-replicate 命令使用 libxapian 的复制协议，使 glass 数据库的
// 副本与复制服务器（xapian-replicate-server，可以是本包的或
// libxapian 的）保持同步。其选项与原生 xapian-replicate 工具一致。
//
// 用法：
//
//	xapian-replicate -h HOST -p PORT [OPTIONS] REPLICA_DIRECTORY
//
// 副本目录会获得两个数据库槽位（replica_0/replica_1）和一个
// 指明当前使用哪个槽位的 XAPIANDB 存根；用 Xapian
// （Xapian::Database("dir")）或 OpenGlass 打开该目录即可搜索副本。
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: bin/xapian-replicate.cc.
// 移植自 xapian-core 2.2.1：bin/xapian-replicate.cc。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/unphp/go-xapian/glass"
)

func main() {
	host := flag.String("h", "", "host to connect to (required)")
	flag.StringVar(host, "host", "", "host to connect to (required)")
	port := flag.Int("p", 0, "port to connect to (required)")
	flag.IntVar(port, "port", 0, "port to connect to (required)")
	master := flag.String("m", "", "replicate database DB from the master (default: REPLICA_DIRECTORY base name)")
	flag.StringVar(master, "master", "", "replicate database DB from the master")
	interval := flag.Uint("i", 60, "seconds between each connection to the master")
	flag.UintVar(interval, "interval", 60, "seconds between each connection to the master")
	reader := flag.Uint("r", 30, "seconds to allow readers to close before applying repeated changesets")
	flag.UintVar(reader, "reader-time", 30, "seconds to allow readers to close before applying repeated changesets")
	timeout := flag.Uint("t", 0, "socket timeout in seconds; 0 for no timeout")
	flag.UintVar(timeout, "timeout", 0, "socket timeout in seconds; 0 for no timeout")
	oneShot := flag.Bool("o", false, "replicate only once and then exit")
	flag.BoolVar(oneShot, "one-shot", false, "replicate only once and then exit")
	force := flag.Bool("f", false, "force a full copy of the database to be sent")
	flag.BoolVar(force, "force-copy", false, "force a full copy of the database to be sent")
	quiet := flag.Bool("q", false, "only report errors")
	flag.BoolVar(quiet, "quiet", false, "only report errors")
	verbose := flag.Bool("v", false, "be more verbose")
	flag.BoolVar(verbose, "verbose", false, "be more verbose")
	flag.Usage = usage
	flag.Parse()
	if flag.NArg() != 1 {
		usage()
		os.Exit(1)
	}
	if *host == "" {
		fmt.Println("Host required - specify with --host=HOST")
		fmt.Println()
		usage()
		os.Exit(1)
	}
	if *port == 0 {
		fmt.Println("Port required - specify with --port=PORT")
		fmt.Println()
		usage()
		os.Exit(1)
	}
	rep, err := glass.NewReplicator(flag.Arg(0), glass.ReplicatorOptions{
		Host: *host, Port: *port, MasterDB: *master,
		Interval:        time.Duration(*interval) * time.Second,
		ReaderCloseTime: time.Duration(*reader) * time.Second,
		Timeout:         time.Duration(*timeout) * time.Second,
		OneShot:         *oneShot, ForceCopy: *force, Quiet: *quiet, Verbose: *verbose,
		Log: &splitWriter{progress: os.Stdout, errors: os.Stderr},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "xapian-replicate:", err)
		os.Exit(1)
	}
	if err := rep.Run(); err != nil {
		os.Exit(1)
	}
}

// splitWriter sends progress to stdout and errors to stderr like the native
// tool (its "xapian-replicate: <error>" lines go to cerr).
// splitWriter 像原生工具一样把进度发送到 stdout、错误发送到 stderr
// （其 "xapian-replicate: <error>" 行写入 cerr）。
type splitWriter struct{ progress, errors *os.File }

func (w *splitWriter) Write(p []byte) (int, error) {
	s := string(p)
	if len(s) >= len("xapian-replicate:") && s[:len("xapian-replicate:")] == "xapian-replicate:" {
		return w.errors.Write(p)
	}
	return w.progress.Write(p)
}

func usage() {
	fmt.Fprint(os.Stderr, `Usage: xapian-replicate [OPTIONS] DATABASE

Options:
  -h, --host=HOST     host to connect to (required)
  -p, --port=PORT     port to connect to (required)
  -m, --master=DB     replicate database DB from the master (default: DATABASE base name)
  -i, --interval=N    wait N seconds between each connection to the master (default: 60)
  -r, --reader-time=N wait N seconds to allow readers time to close before
                      applying repeated changesets (default: 30)
  -t, --timeout=N     socket timeout in seconds; 0 for no timeout (default: 0)
  -f, --force-copy    force a full copy of the database to be sent
  -o, --one-shot      replicate only once and then exit
  -q, --quiet         only report errors
  -v, --verbose       be more verbose
`)
}
