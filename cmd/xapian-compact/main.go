// Command xapian-compact compacts a glass database into a fresh copy, like
// libxapian's xapian-compact: every table is rebuilt by sequential insertion
// so the result has no free blocks and no superseded revisions, and it is a
// single new revision that libxapian opens like any glass database.
//
// Usage:
//
//	xapian-compact [-b BLOCKSIZE] [-f | -ff] [-k] [-s] SOURCE DEST
//
// BLOCKSIZE is a power of two between 2K and 64K (default: the source's).
// -f/-ff fill blocks maximally (FULL/FULLER); -k keeps the source UUID (only
// safe when the copy replaces the original, since replicas identify their
// master by UUID); -s writes a single-file database (read-only, like
// libxapian's).  A directory destination that already exists is refused; a
// single-file destination is created or overwritten, as with xapian-compact.
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: bin/xapian-compact.cc.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// xapian-compact 命令把 glass 数据库压缩到一个全新的副本，类似 libxapian 的
// xapian-compact：每张表都通过顺序插入重建，因此结果没有空闲块，也没有被
// 取代的修订号，并且是 libxapian 像打开任何 glass 数据库一样可以打开的一个
// 新修订号。
//
// 用法：
//
//	xapian-compact [-b BLOCKSIZE] [-f | -ff] [-k] [-s] SOURCE DEST
//
// BLOCKSIZE 是 2K 到 64K 之间的 2 的幂（默认使用源数据库的值）。
// -f/-ff 以最大填充方式填满块（FULL/FULLER）；-k 保留源 UUID（仅当副本替换
// 原库时才安全，因为副本通过 UUID 识别其主库）；-s 写出单文件数据库（只读，
// 与 libxapian 相同）。若目标目录已存在则拒绝；单文件目标按 xapian-compact
// 的行为创建或覆盖。
//
// 本文件移植自 xapian-core 2.2.1：bin/xapian-compact.cc。

package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/unphp/go-xapian/glass"
)

func main() {
	blocksize := flag.String("b", "", "output block size (e.g. 8K); default the source's")
	full := flag.Bool("f", false, "full compaction (fill blocks maximally)")
	fuller := flag.Bool("ff", false, "fuller compaction (same as -f)")
	keep := flag.Bool("k", false, "keep the source UUID instead of generating a new one")
	single := flag.Bool("s", false, "produce a single-file database")
	flag.BoolVar(single, "single-file", false, "produce a single-file database")
	flag.Usage = usage
	flag.Parse()
	if flag.NArg() != 2 {
		usage()
		os.Exit(1)
	}
	opts := glass.CompactOptions{KeepUUID: *keep, SingleFile: *single}
	if *fuller {
		opts.Level = glass.CompactionFuller
	} else if *full {
		opts.Level = glass.CompactionFull
	}
	if *blocksize != "" {
		bs, err := parseBlockSize(*blocksize)
		if err != nil {
			fmt.Fprintf(os.Stderr, "xapian-compact: Bad value '%s' passed for blocksize, %v\n", *blocksize, err)
			os.Exit(1)
		}
		opts.BlockSize = bs
	}
	if err := glass.Compact(flag.Arg(0), flag.Arg(1), opts); err != nil {
		fmt.Fprintf(os.Stderr, "xapian-compact: %v\n", err)
		os.Exit(1)
	}
}

// parseBlockSize accepts the forms xapian-compact takes: a plain number of
// bytes, or a number followed by K or M.
// parseBlockSize 接受 xapian-compact 所采用的写法：纯字节数，或后跟 K 或 M 的数字。
func parseBlockSize(s string) (int, error) {
	n, mult := 0, 1
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
			n = n*10 + int(c-'0')
		case (c == 'K' || c == 'k') && mult == 1:
			mult = 1024
		case (c == 'M' || c == 'm') && mult == 1:
			mult = 1024 * 1024
		default:
			return 0, fmt.Errorf("must be a power of 2 between 2K and 64K")
		}
	}
	n *= mult
	if n < 2048 || n > 65536 || n&(n-1) != 0 {
		return 0, fmt.Errorf("must be a power of 2 between 2K and 64K")
	}
	return n, nil
}

func usage() {
	fmt.Fprint(os.Stderr, `Usage: xapian-compact [OPTIONS] SOURCE DEST

Options:
  -b BLOCKSIZE   block size to use for the output (e.g. 8K), a power of 2 between 2K and 64K
  -f             full compaction (fill blocks maximally)
  -ff            fuller compaction (same as -f)
  -k             keep the source UUID (only safe when replacing the original)
  -s, --single-file  produce a single-file database
`)
}
