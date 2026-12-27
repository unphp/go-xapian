// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"time"
)

// ReplicatorOptions configures a Replicator (the daemon behind
// xapian-replicate).  Defaults match libxapian's tool.
type ReplicatorOptions struct {
	// Host and Port of the replication server (required).
	Host string
	Port int
	// MasterDB is the database name on the server; defaults to the replica
	// directory's base name, like xapian-replicate.
	MasterDB string
	// Interval is the pause between synchronisations; 0 loops immediately
	// (the xapian-replicate command defaults to 60s, like the native tool).
	Interval time.Duration
	// ReaderCloseTime is how long readers of the live slot are given to
	// close before it is advanced in place; 0 disables the wait (the
	// xapian-replicate command defaults to 30s, like the native tool).
	ReaderCloseTime time.Duration
	// Timeout bounds each network operation; 0 means no timeout.
	Timeout time.Duration
	// OneShot synchronises once and returns.
	OneShot bool
	// ForceCopy requests a full copy on the first synchronisation.
	ForceCopy bool
	// Quiet suppresses progress output; Verbose prints every step.
	Quiet, Verbose bool
	// Log receives progress and error output (default os.Stderr).
	Log io.Writer
}

// Replicator synchronises a replica with a master, either once or on an
// interval, mirroring the xapian-replicate tool (bin/xapian-replicate.cc).
type Replicator struct {
	opts    ReplicatorOptions
	replica *Replica
	addr    string
	master  string
	log     io.Writer
	force   bool
}

// ErrReplicationFailed marks the master reporting FAIL (the libxapian
// "Unable to fully synchronise" NetworkError); the daemon logs it and
// retries, while one-shot mode returns it.
var ErrReplicationFailed = errors.New("glass: replication failed")

// NewReplicator validates the options and prepares the daemon.
func NewReplicator(replicaPath string, opts ReplicatorOptions) (*Replicator, error) {
	if opts.Host == "" {
		return nil, errors.New("glass: host required")
	}
	if opts.Port <= 0 || opts.Port > 65535 {
		return nil, fmt.Errorf("glass: invalid port %d", opts.Port)
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	rep, err := NewReplica(replicaPath)
	if err != nil {
		return nil, err
	}
	rep.SetReaderCloseTime(opts.ReaderCloseTime)
	rep.SetTimeout(opts.Timeout)
	master := opts.MasterDB
	if master == "" {
		master = filepath.Base(replicaPath)
	}
	return &Replicator{opts: opts, replica: rep,
		addr:   net.JoinHostPort(opts.Host, fmt.Sprint(opts.Port)),
		master: master, log: opts.Log, force: opts.ForceCopy}, nil
}

// isRetryableReplicationError reports whether err is the equivalent of a
// Xapian::NetworkError in replication (connection or protocol failure, or the
// master sending FAIL), which the daemon logs and retries.  Local database
// errors stop it, as they do the native tool.
func isRetryableReplicationError(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, ErrReplicationFailed) ||
		errors.Is(err, ErrReplicationProtocol) || isConnError(err)
}

// Run performs synchronisations until OneShot completes one or Stop is
// called.  Network errors are logged and retried after Interval (except in
// one-shot mode, where they are returned); other errors end the run.
func (r *Replicator) Run() error {
	for {
		err := r.syncOnce()
		if err != nil {
			fmt.Fprintln(r.log, "xapian-replicate:", err)
			if r.opts.OneShot || !isRetryableReplicationError(err) {
				return err
			}
		}
		if r.opts.OneShot {
			return nil
		}
		time.Sleep(r.opts.Interval)
	}
}

// syncOnce performs one synchronisation and reports like the native tool.
func (r *Replicator) syncOnce() error {
	if r.opts.Verbose {
		fmt.Fprintf(r.log, "Connecting to %s\n", r.addr)
		fmt.Fprintf(r.log, "Getting update for %s from %s\n", r.replica.path, r.master)
	}
	info, err := r.replica.Replicate(r.addr, r.master, r.force)
	if err != nil {
		return err
	}
	// xapian-replicate clears force_copy only after a successful update, so
	// a failed first attempt still forces the copy on the next one.
	r.force = false
	if r.opts.Verbose {
		state := "no changes to live database"
		if info.Changed {
			state = "new live database"
		}
		fmt.Fprintf(r.log, "Update complete: %d copies, %d changesets, %s\n",
			info.FullcopyCount, info.ChangesetCount, state)
	}
	if info.FullcopyCount > 0 && !info.Changed && !r.opts.Quiet {
		fmt.Fprintln(r.log, "Replication using a full copy failed.  This usually means that the master\n"+
			"database is changing too frequently.  Ensure that sufficient changesets are\n"+
			"present by setting XAPIAN_MAX_CHANGESETS on the master.")
	}
	return nil
}

// isConnError reports whether err is a connection-level failure worth
// retrying (closed connection, reset, EOF).
func isConnError(err error) bool {
	for _, s := range []string{"connection reset", "broken pipe", "EOF", "connection refused", "use of closed"} {
		if len(err.Error()) >= len(s) && contains(err.Error(), s) {
			return true
		}
	}
	return false
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
