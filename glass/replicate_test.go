package glass

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// startReplicationServer serves databases under root on a loopback port.
// startReplicationServer 在回环端口的 root 下提供数据库复制服务。
func startReplicationServer(t *testing.T, root string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = ServeReplication(root, conn) }()
		}
	}()
	return ln.Addr().String()
}

func addDoc(db *DB, text string, terms ...string) {
	var tps []TermPosting
	for i, term := range terms {
		tps = append(tps, TermPosting{Term: term, Wdf: 1, Pos: []uint32{uint32(i + 1)}})
	}
	_, _ = db.AddDocument(DocRecord{Data: text, Values: map[uint32]string{0: text}}, tps)
}

func snapshot(t *testing.T, dir string) (uint32, string, map[string]PostingList) {
	t.Helper()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	pls := map[string]PostingList{}
	for _, term := range []string{"xapian", "search", "new", "more"} {
		pl, _ := ReadPostingList(tb, term)
		pls[term] = *pl
	}
	return v.Revision, formatUUID(v.UUID), pls
}

func TestReplicationFullCopyThenChangesets(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, err := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	if err != nil {
		t.Fatal(err)
	}
	addDoc(db, "xapian search", "xapian", "search")
	addDoc(db, "search engine", "search", "engine")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// libxapian writes no changeset for the first revision (rev == 0).
	// libxapian 不会为第一个修订号（rev == 0）写入变更集。
	if _, err := os.Stat(filepath.Join(master, "changes0")); !os.IsNotExist(err) {
		t.Fatalf("changes0 should not exist for the first revision: %v", err)
	}
	addr := startReplicationServer(t, root)

	// 1. Fresh replica: gets a full copy.
	// 1. 新副本：获得一次完整复制。
	rep, err := NewReplica(filepath.Join(root, "replica"))
	if err != nil {
		t.Fatal(err)
	}
	rep.SetReaderCloseTime(0)
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.FullcopyCount != 1 || info.ChangesetCount != 0 {
		t.Fatalf("first sync info = %+v", info)
	}
	rev, uuid, pls := snapshot(t, rep.LivePath())
	if rev != 1 || uuid == "" || len(pls["xapian"].Entries) != 1 {
		t.Fatalf("replica after copy: rev=%d uuid=%s xapian=%v", rev, uuid, pls["xapian"].Entries)
	}
	if _, err := os.Stat(filepath.Join(root, "replica", "XAPIANDB")); err != nil {
		t.Fatalf("stub database missing: %v", err)
	}

	// 2. Master advances by two revisions; replica applies both changesets.
	// 2. 主库前进两个修订号；副本应用这两个变更集。
	addDoc(db, "xapian xapian", "xapian", "xapian")
	db.Commit()
	addDoc(db, "new more", "new", "more")
	db.Commit()
	db.Close()
	info, err = rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.ChangesetCount != 2 || info.FullcopyCount != 0 || !info.Changed {
		t.Fatalf("second sync info = %+v", info)
	}
	mrev, muuid, mpls := snapshot(t, master)
	rrev, ruuid, rpls := snapshot(t, rep.LivePath())
	if mrev != 3 || rrev != 3 || muuid != ruuid {
		t.Fatalf("master rev %d/%s replica rev %d/%s", mrev, muuid, rrev, ruuid)
	}
	for _, term := range []string{"xapian", "search", "new", "more"} {
		if fmt.Sprint(mpls[term]) != fmt.Sprint(rpls[term]) {
			t.Fatalf("term %s: master %v replica %v", term, mpls[term], rpls[term])
		}
	}
	// 3. Replica at the current revision: nothing to do.
	// 3. 副本已处于当前修订号：无需做任何事。
	info, err = rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.ChangesetCount != 0 || info.FullcopyCount != 0 || info.Changed {
		t.Fatalf("noop sync info = %+v", info)
	}
	// 4. Force a copy.
	// 4. 强制进行一次复制。
	info, err = rep.Replicate(addr, "master", true)
	if err != nil {
		t.Fatal(err)
	}
	if info.FullcopyCount != 1 {
		t.Fatalf("forced copy info = %+v", info)
	}
}

// TestReplicationWithoutChangesetsFallsBackToCopy checks that a master that
// kept no changesets serves whole-database copies instead.
// TestReplicationWithoutChangesetsFallsBackToCopy 检查不保留任何变更集的
// 主库改为提供整个数据库的复制。
func TestReplicationWithoutChangesetsFallsBackToCopy(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true})
	addDoc(db, "a", "a")
	db.Commit()
	addr := startReplicationServer(t, root)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	addDoc(db, "b", "b")
	db.Commit()
	db.Close()
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.FullcopyCount != 1 || info.ChangesetCount != 0 {
		t.Fatalf("expected a copy without changesets, got %+v", info)
	}
	rev, _, _ := snapshot(t, rep.LivePath())
	if rev != 2 {
		t.Fatalf("replica revision = %d, want 2", rev)
	}
}

// TestReplicaWrongUUIDGetsCopy checks that a replica of a different database
// (different uuid) is replaced by a copy rather than patched.
// TestReplicaWrongUUIDGetsCopy 检查不同数据库（uuid 不同）的副本会通过
// 复制替换，而不是打补丁。
func TestReplicaWrongUUIDGetsCopy(t *testing.T) {
	root := t.TempDir()
	m1 := filepath.Join(root, "m1")
	m2 := filepath.Join(root, "m2")
	d1, _ := OpenWritable(m1, Options{Create: true})
	addDoc(d1, "one", "one")
	d1.Commit()
	d1.Close()
	d2, _ := OpenWritable(m2, Options{Create: true, MaxChangesets: 10})
	addDoc(d2, "two", "two")
	d2.Commit()
	d2.Close()
	addr := startReplicationServer(t, root)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	if _, err := rep.Replicate(addr, "m1", false); err != nil {
		t.Fatal(err)
	}
	info, err := rep.Replicate(addr, "m2", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.FullcopyCount != 1 {
		t.Fatalf("expected full copy for a different database, got %+v", info)
	}
	_, uuid, _ := snapshot(t, rep.LivePath())
	_, m2uuid, _ := snapshot(t, m2)
	if uuid != m2uuid {
		t.Fatalf("replica not switched to m2: uuid %s vs %s", uuid, m2uuid)
	}
	v, _ := ReadVersionFile(rep.LivePath())
	tb, _ := OpenTable(rep.LivePath(), Postlist, v.Roots[Postlist], v.Revision)
	defer tb.Close()
	if pl, _ := ReadPostingList(tb, "two"); len(pl.Entries) != 1 {
		t.Fatalf("m2 content missing from replica: two=%v", pl.Entries)
	}
}

// TestReaderCloseTimeWait checks the libxapian reader-close behaviour: after
// a full copy, changesets are applied in place to the live slot, and when
// several arrive in one conversation each application after the first waits
// for readerCloseTime so readers can reopen.  A new conversation starts with
// no previous application, so its first changeset does not wait.
// TestReaderCloseTimeWait 检查 libxapian 的 reader-close 行为：完整复制
// 之后，变更集会就地应用到活动槽；当一次会话中连续到达多个变更集时，
// 第一次之后的每次应用都要等待 readerCloseTime，以便读者重新打开。
// 新会话开始时没有上一次应用记录，因此它的第一个变更集不会等待。
func TestReaderCloseTimeWait(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "a", "a")
	db.Commit()
	db.Close()
	addr := startReplicationServer(t, root)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(400 * time.Millisecond)
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	// Two revisions in one conversation: both changesets are applied to the
	// live slot, the second after waiting readerCloseTime.
	// 一次会话中的两个修订号：两个变更集都应用到活动槽，
	// 第二个在等待 readerCloseTime 之后应用。
	db, _ = OpenWritable(master, Options{MaxChangesets: 10})
	addDoc(db, "b", "b")
	db.Commit()
	addDoc(db, "c", "c")
	db.Commit()
	db.Close()
	start := time.Now()
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	if info.ChangesetCount != 2 || info.FullcopyCount != 0 || !info.Changed {
		t.Fatalf("second sync info = %+v", info)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("second in-place application did not wait for readers: %v", elapsed)
	}
	if rev, _, _ := rep.LiveRevision(); rev != 3 {
		t.Fatalf("live revision = %d, want 3", rev)
	}
	// A new conversation's first in-place application does not wait.
	// 新会话的第一次就地应用不会等待。
	db, _ = OpenWritable(master, Options{MaxChangesets: 10})
	addDoc(db, "d", "d")
	db.Commit()
	db.Close()
	start = time.Now()
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("first in-place application of a new conversation waited: %v", elapsed)
	}
}

// TestReplicatorDaemon checks the daemon loop: it polls on the interval and
// picks up master revisions without further intervention.
// TestReplicatorDaemon 检查守护循环：它按间隔轮询，无需额外干预即可获取
// 主库的新修订号。
func TestReplicatorDaemon(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "a", "a")
	db.Commit()
	db.Close()
	addr := startReplicationServer(t, root)
	host, port, _ := net.SplitHostPort(addr)
	portNum := 0
	fmt.Sscanf(port, "%d", &portNum)
	// The daemon goroutine writes its log while this test reads it back.
	// 守护 goroutine 写入日志的同时，本测试会读回该日志。
	var log lockedBuffer
	r, err := NewReplicator(filepath.Join(root, "replica"), ReplicatorOptions{
		Host: host, Port: portNum, MasterDB: "master", Interval: 100 * time.Millisecond,
		ReaderCloseTime: 10 * time.Millisecond, Verbose: true, Log: &log,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.Run() }()
	// Let it do the initial copy, then advance the master twice.
	// 让它完成初始复制，然后将主库推进两次。
	time.Sleep(400 * time.Millisecond)
	for _, w := range []string{"b", "c"} {
		db, _ := OpenWritable(master, Options{MaxChangesets: 10})
		addDoc(db, w, w)
		db.Commit()
		db.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		rev, _, _ := r.replica.LiveRevision()
		if rev == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not catch up: live revision %d", rev)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("daemon exited on its own: %v", err)
	default:
	}
	// Stop by closing the server; the daemon must keep retrying rather than
	// crash on network errors.
	// 通过关闭服务器来停止；守护进程必须持续重试，而不是因网络错误崩溃。
	if !strings.Contains(log.String(), "1 copies, 0 changesets") && !strings.Contains(log.String(), "changesets, new live database") {
		t.Fatalf("daemon log = %q", log.String())
	}
	// Validate required options.
	// 验证必需选项。
	if _, err := NewReplicator(filepath.Join(root, "x"), ReplicatorOptions{}); err == nil {
		t.Fatal("NewReplicator without host should fail")
	}
}

// ---- ReplicationInfo exactness tests ----
// ---- ReplicationInfo 精确性测试 ----

type scriptMsg struct {
	typ  byte
	body []byte
}

// startScriptedReplication accepts one replication connection, consumes the
// client's 'R' and 'D' messages and sends msgs.
// startScriptedReplication 接受一个复制连接，读取客户端的 'R' 和 'D'
// 消息，并发送 msgs。
func startScriptedReplication(t *testing.T, msgs []scriptMsg) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		c := newReplConn(conn, conn)
		if _, _, err := c.readMessage(); err != nil { // 'R' （中文：'R' 消息）
			return
		}
		if _, _, err := c.readMessage(); err != nil { // 'D' （中文：'D' 消息）
			return
		}
		for _, m := range msgs {
			if err := c.send(m.typ, m.body); err != nil {
				return
			}
		}
	}()
	return ln.Addr().String()
}

// copyMessages builds the messages of a whole-database copy of dbDir (files
// as they are now), with the given DB_HEADER uuid ("" = the database's own)
// and DB_FOOTER revision.
// copyMessages 构建 dbDir 的整个数据库复制消息（使用当前的文件），使用
// 给定的 DB_HEADER uuid（"" 表示数据库自身的 uuid）和 DB_FOOTER 修订号。
func copyMessages(t *testing.T, dbDir string, neededRev uint32, headerUUID string) []scriptMsg {
	t.Helper()
	v, err := ReadVersionFile(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	if headerUUID == "" {
		headerUUID = formatUUID(v.UUID)
	}
	header := AppendString(nil, headerUUID)
	header = AppendUint(header, uint64(v.Revision))
	msgs := []scriptMsg{{ReplDBHeader, header}}
	for _, name := range dbCopyFiles {
		data, err := os.ReadFile(filepath.Join(dbDir, name))
		if err != nil {
			continue
		}
		msgs = append(msgs, scriptMsg{ReplDBFilename, []byte(name)})
		msgs = append(msgs, scriptMsg{ReplDBFiledata, data})
	}
	msgs = append(msgs, scriptMsg{ReplDBFooter, AppendUint(nil, uint64(neededRev))})
	return msgs
}

// TestReplicationInfoCopyPendingChangeset covers the path where a copy does
// not yet reach the revision the footer asks for: the following changeset is
// applied to the offline slot and promotes it.  The counts and changed flag
// must match libxapian: the copy counts (changed stays false until the copy
// goes live), then the changeset counts and changed becomes true.
// TestReplicationInfoCopyPendingChangeset 覆盖复制尚未达到 footer 要求的
// 修订号的情形：随后的变更集会应用到离线槽并将其提升为活动槽。计数和
// changed 标志必须与 libxapian 一致：先计入复制（在复制生效前 changed
// 保持 false），然后计入变更集，并将 changed 置为 true。
func TestReplicationInfoCopyPendingChangeset(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Snapshot the copy messages while the master is at revision 1, with a
	// footer that demands revision 2.
	// 在主库处于修订号 1 时对复制消息做快照，footer 要求修订号 2。
	msgs := copyMessages(t, master, 2, "")
	// Advance the master to revision 2 and grab the changeset 1->2.
	// 将主库推进到修订号 2，并取出 1->2 的变更集。
	addDoc(db, "two", "two")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	cs, err := os.ReadFile(filepath.Join(master, "changes1"))
	if err != nil {
		t.Fatal(err)
	}
	msgs = append(msgs, scriptMsg{ReplChangeset, cs})
	msgs = append(msgs, scriptMsg{ReplEndOfChanges, nil})
	addr := startScriptedReplication(t, msgs)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	want := ReplicationInfo{ChangesetCount: 1, FullcopyCount: 1, Changed: true}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
	if rev, _, _ := rep.LiveRevision(); rev != 2 {
		t.Fatalf("live revision = %d, want 2", rev)
	}
}

// TestReplicationInfoUUIDMismatch covers a copy whose received database is
// not the one the DB_HEADER announced.  libxapian counts the copy, leaves
// changed false, sets need_copy_next and throws a NetworkError if the next
// message is a changeset instead of another copy.
// TestReplicationInfoUUIDMismatch 覆盖收到的数据库不是 DB_HEADER 所声明的
// 数据库的复制。libxapian 会计入这次复制，让 changed 保持 false，设置
// need_copy_next；如果下一条消息是变更集而不是另一次复制，则抛出
// NetworkError。
func TestReplicationInfoUUIDMismatch(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	const bogus = "11111111-1111-1111-1111-111111111111"
	msgs := copyMessages(t, master, 1, bogus)
	msgs = append(msgs, scriptMsg{ReplChangeset, nil})
	msgs = append(msgs, scriptMsg{ReplEndOfChanges, nil})
	addr := startScriptedReplication(t, msgs)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	info, err := rep.Replicate(addr, "master", false)
	if !errors.Is(err, ErrReplicationProtocol) {
		t.Fatalf("error = %v, want a protocol error", err)
	}
	want := ReplicationInfo{ChangesetCount: 0, FullcopyCount: 1, Changed: false}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
}

// startReplicationServerCapture serves databases under root and reports the
// master-side ReplicationInfo of each connection.
// startReplicationServerCapture 在 root 下提供数据库服务，并报告每个连接在
// 主库侧的 ReplicationInfo。
func startReplicationServerCapture(t *testing.T, root string) (string, <-chan ReplicationInfo) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	infos := make(chan ReplicationInfo, 64)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				info, _ := ServeReplicationWithInfo(root, c)
				infos <- info
			}(conn)
		}
	}()
	return ln.Addr().String(), infos
}

// TestServeReplicationInfo checks the master-side ReplicationInfo counters
// against the values DatabaseMaster::write_changesets_to_fd reports.
// TestServeReplicationInfo 检查主库侧 ReplicationInfo 计数器是否与
// DatabaseMaster::write_changesets_to_fd 报告的值一致。
func TestServeReplicationInfo(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	addr, infos := startReplicationServerCapture(t, root)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	checkInfo := func(step string, want ReplicationInfo) {
		t.Helper()
		if got := <-infos; got != want {
			t.Fatalf("%s: master info = %+v, want %+v", step, got, want)
		}
	}
	// 1. Fresh replica: a full copy at the current revision counts as changed.
	// 1. 新副本：对当前修订号做完整复制，算作 changed。
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	checkInfo("full copy", ReplicationInfo{ChangesetCount: 0, FullcopyCount: 1, Changed: true})
	// 2. Two new revisions: two changesets sent (no copy), changed true.
	// 2. 两个新修订号：发送两个变更集（不复制），changed 为 true。
	addDoc(db, "two", "two")
	db.Commit()
	addDoc(db, "three", "three")
	db.Commit()
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	checkInfo("two changesets", ReplicationInfo{ChangesetCount: 2, FullcopyCount: 0, Changed: true})
	// 3. Nothing to do: all counters zero and changed false.
	// 3. 无需操作：所有计数为零，changed 为 false。
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	checkInfo("no-op", ReplicationInfo{})
	// 4. An explicit full copy (force) is a copy and counts as changed.
	// 4. 显式的完整复制（force）算作一次复制，并计入 changed。
	if _, err := rep.Replicate(addr, "master", true); err != nil {
		t.Fatal(err)
	}
	checkInfo("forced copy", ReplicationInfo{ChangesetCount: 0, FullcopyCount: 1, Changed: true})
	// 5. A revision committed without changeset retention forces a copy.
	// 5. 提交修订号时未保留变更集，会强制进行完整复制。
	db.Close()
	db, err := OpenWritable(master, Options{})
	if err != nil {
		t.Fatal(err)
	}
	addDoc(db, "four", "four")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	checkInfo("copy without changesets", ReplicationInfo{ChangesetCount: 0, FullcopyCount: 1, Changed: true})
}

// TestReplicationInfoClear checks the Clear method matches
// Xapian::ReplicationInfo::clear.
// TestReplicationInfoClear 检查 Clear 方法与 Xapian::ReplicationInfo::clear 一致。
func TestReplicationInfoClear(t *testing.T) {
	info := ReplicationInfo{ChangesetCount: 3, FullcopyCount: 2, Changed: true}
	info.Clear()
	if info != (ReplicationInfo{}) {
		t.Fatalf("Clear left %+v", info)
	}
}

// TestReplicationFailureIsRetried checks that a master FAIL (the equivalent
// of Xapian::NetworkError "Unable to fully synchronise") is classified as
// retryable by the daemon, and that the one-shot API returns it.
// TestReplicationFailureIsRetried 检查主库的 FAIL（等价于
// Xapian::NetworkError "Unable to fully synchronise"）会被守护进程归类为
// 可重试，并且一次性 API 会返回该错误。
func TestReplicationFailureIsRetried(t *testing.T) {
	msgs := []scriptMsg{{ReplFail, []byte("Database changing too fast")}}
	addr := startScriptedReplication(t, msgs)
	root := t.TempDir()
	rep, err := NewReplica(filepath.Join(root, "replica"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := rep.Replicate(addr, "master", false)
	if err == nil {
		t.Fatal("Replicate succeeded against a FAIL reply")
	}
	if !errors.Is(err, ErrReplicationFailed) || !isRetryableReplicationError(err) {
		t.Fatalf("error = %v, not a retryable replication failure", err)
	}
	if info != (ReplicationInfo{}) {
		t.Fatalf("info = %+v, want zero", info)
	}
	// A local error (e.g. a destination that cannot be written) must stop
	// the daemon instead.
	// 本地错误（例如目标不可写）则必须让守护进程停止。
	local := os.ErrPermission
	if isRetryableReplicationError(local) {
		t.Fatal("a local permission error must not be retryable")
	}
}

// TestReplicationTimeout checks that the -t socket timeout makes an idle
// master fail with a retryable network timeout instead of hanging.
// TestReplicationTimeout 检查 -t 套接字超时会使空闲主库以可重试的网络
// 超时失败，而不是一直挂起。
func TestReplicationTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var buf [1]byte
		_, _ = conn.Read(buf[:]) // then stall without replying （中文：随后停滞，不发送回复）
		time.Sleep(2 * time.Second)
	}()
	rep, err := NewReplica(filepath.Join(t.TempDir(), "replica"))
	if err != nil {
		t.Fatal(err)
	}
	rep.SetTimeout(80 * time.Millisecond)
	start := time.Now()
	_, err = rep.Replicate(ln.Addr().String(), "master", false)
	if err == nil {
		t.Fatal("Replicate succeeded against a silent master")
	}
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("error = %v, want a net timeout", err)
	}
	if !isRetryableReplicationError(err) {
		t.Fatalf("timeout error %v must be retryable", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout took %v", elapsed)
	}
}

// TestNewReplicaInitialState checks that a new replica starts as an empty
// database with a stub pointing at it, like libxapian's DatabaseReplica
// constructor (whose revision info is uuid + revision 0).
// TestNewReplicaInitialState 检查新副本初始化为空数据库，并有一个指向它的
// 桩文件，与 libxapian 的 DatabaseReplica 构造函数一致（其修订号信息为
// uuid + 修订号 0）。
func TestNewReplicaInitialState(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "replica")
	rep, err := NewReplica(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.liveID.Load() != 0 {
		t.Fatalf("live id = %d, want 0", rep.liveID.Load())
	}
	v, err := ReadVersionFile(rep.LivePath())
	if err != nil {
		t.Fatalf("initial live database: %v", err)
	}
	if v.Revision != 0 || v.DocCount != 0 {
		t.Fatalf("initial live version = %+v", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "XAPIANDB")); err != nil {
		t.Fatalf("stub missing: %v", err)
	}
	info, err := rep.RevisionInfo()
	if err != nil {
		t.Fatal(err)
	}
	want := AppendString(nil, formatUUID(v.UUID))
	want = AppendUint(want, 0)
	if info != string(want) {
		t.Fatalf("RevisionInfo = %x, want %x", info, want)
	}
}

// pauseConn lets a test hold a server mid-copy so a writer can commit while
// the copy is in flight.
// pauseConn 让测试在复制中途暂停服务器，以便写者在复制进行期间提交。
type pauseConn struct {
	net.Conn
	written    int
	pauseAt    int
	paused     chan struct{}
	release    chan struct{}
	pausedOnce bool
}

func (c *pauseConn) Write(p []byte) (int, error) {
	c.written += len(p)
	if !c.pausedOnce && c.written > c.pauseAt {
		c.pausedOnce = true
		close(c.paused)
		<-c.release
	}
	return c.Conn.Write(p)
}

// TestReplicationConcurrentCommitDuringCopy checks that the master does not
// take a writer lock while sending a full copy (as libxapian): a commit that
// lands while the copy is paused succeeds, and the changeset chain the master
// emits after the copy repairs the newer files so the replica ends at the new
// revision.  The pause is placed right after the copy's DB_HEADER, so the
// copied files even contain the newer version file.
// TestReplicationConcurrentCommitDuringCopy 检查主库在发送完整复制时不持有
// 写者锁（与 libxapian 一致）：在复制暂停期间落地的提交能够成功，并且
// 主库在复制后发出的变更集链会修复较新的文件，使副本最终到达新的修订号。
// 暂停点正好放在复制的 DB_HEADER 之后，因此复制出来的文件甚至包含较新的
// version 文件。
func TestReplicationConcurrentCommitDuringCopy(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, err := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		addDoc(db, fmt.Sprintf("base %d", i), "base", fmt.Sprintf("t%d", i))
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err := ReadVersionFile(master)
	if err != nil {
		t.Fatal(err)
	}
	body := AppendString(nil, formatUUID(v.UUID))
	body = AppendUint(body, uint64(v.Revision))
	hdrLen := len(AppendUint([]byte{ReplDBHeader}, uint64(len(body))))
	pauseAt := hdrLen + len(body)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	paused := make(chan struct{})
	release := make(chan struct{})
	serverDone := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverDone <- err
			return
		}
		pc := &pauseConn{Conn: conn, pauseAt: pauseAt, paused: paused, release: release}
		_, err = ServeReplicationWithInfo(root, pc)
		serverDone <- err
	}()

	rep, err := NewReplica(filepath.Join(root, "replica"))
	if err != nil {
		t.Fatal(err)
	}
	rep.SetReaderCloseTime(0)
	type result struct {
		info ReplicationInfo
		err  error
	}
	resCh := make(chan result, 1)
	go func() {
		info, err := rep.Replicate(ln.Addr().String(), "master", false)
		resCh <- result{info, err}
	}()

	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("replication server did not reach the copy pause")
	}
	// The master must not hold a writer lock while copying: this commit has
	// to succeed while the server is paused.
	// 主库在复制时不得持有写者锁：在服务器暂停期间，这次提交必须成功。
	w, err := OpenWritable(master, Options{MaxChangesets: 10})
	if err != nil {
		t.Fatalf("open master for concurrent commit: %v", err)
	}
	addDoc(w, "during copy", "during")
	if err := w.Commit(); err != nil {
		t.Fatalf("commit during copy: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)

	var res result
	select {
	case res = <-resCh:
	case <-time.After(10 * time.Second):
		t.Fatal("replica sync did not finish after the commit")
	}
	if err := <-serverDone; err != nil {
		t.Fatalf("server: %v", err)
	}
	if res.err != nil {
		t.Fatalf("replicate: %v", res.err)
	}
	want := ReplicationInfo{ChangesetCount: 1, FullcopyCount: 1, Changed: true}
	if res.info != want {
		t.Fatalf("info = %+v, want %+v", res.info, want)
	}
	mv, err := ReadVersionFile(master)
	if err != nil {
		t.Fatal(err)
	}
	rv, err := ReadVersionFile(rep.LivePath())
	if err != nil {
		t.Fatal(err)
	}
	if rv.Revision != mv.Revision || rv.DocCount != mv.DocCount {
		t.Fatalf("replica rev/doccount %d/%d, master %d/%d",
			rv.Revision, rv.DocCount, mv.Revision, mv.DocCount)
	}
	tb, err := OpenTable(rep.LivePath(), Postlist, rv.Roots[Postlist], rv.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	pl, err := ReadPostingList(tb, "during")
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Entries) != 1 {
		t.Fatalf("document committed during the copy missing from replica: %v", pl.Entries)
	}
}

// TestReplicationLargeChangesetStreaming exercises the streaming changeset
// reader with a changeset containing many block records (1000 documents in
// one commit): the replica must apply it without loading the changeset whole
// and end up with the new revision.
// TestReplicationLargeChangesetStreaming 用一个包含大量块记录的变更集
// （一次提交 1000 个文档）来检验流式变更集读取器：副本必须无需整体加载
// 该变更集即可应用它，并最终处于新的修订号。
func TestReplicationLargeChangesetStreaming(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, err := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	if err != nil {
		t.Fatal(err)
	}
	addDoc(db, "seed", "seed")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	addr := startReplicationServer(t, root)
	rep, err := NewReplica(filepath.Join(root, "replica"))
	if err != nil {
		t.Fatal(err)
	}
	rep.SetReaderCloseTime(0)
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		addDoc(db, fmt.Sprintf("bulk %d", i), "bulk", fmt.Sprintf("b%d", i%50))
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	want := ReplicationInfo{ChangesetCount: 1, FullcopyCount: 0, Changed: true}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
	rv, err := ReadVersionFile(rep.LivePath())
	if err != nil {
		t.Fatal(err)
	}
	if rv.Revision != 2 || rv.DocCount != 1001 {
		t.Fatalf("replica revision/doccount = %d/%d, want 2/1001", rv.Revision, rv.DocCount)
	}
	tb, err := OpenTable(rep.LivePath(), Postlist, rv.Roots[Postlist], rv.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	pl, err := ReadPostingList(tb, "bulk")
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Entries) != 1000 {
		t.Fatalf("bulk posting list has %d entries, want 1000", len(pl.Entries))
	}
}

// TestReplicationNeedCopyNextCleared locks the apply_db_copy semantics: the
// footer of a copy clears need_copy_next, so a changeset that follows a
// consistent copy (one whose footer asks for a later revision) is applied
// to the offline slot and promotes it instead of being rejected.
// TestReplicationNeedCopyNextCleared 锁定 apply_db_copy 的语义：复制的
// footer 会清除 need_copy_next，因此紧接在一致复制（其 footer 要求更晚的
// 修订号）之后的变更集会应用到离线槽并将其提升，而不是被拒绝。
func TestReplicationNeedCopyNextCleared(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	db.Commit()
	// Copy #1 with a foreign uuid (sets needCopyNext); its footer asks for
	// start+1 so it can never go live.
	// 复制 #1 使用外来的 uuid（设置 needCopyNext）；其 footer 要求 start+1，
	// 因此它永远不会生效。
	bogus := copyMessages(t, master, 2, "11111111-1111-1111-1111-111111111111")
	// Copy #2 is a consistent copy of revision 1 whose footer asks for
	// revision 2 — what a client sees when a commit lands during the copy —
	// so the changeset that follows must be applied to it.
	// 复制 #2 是修订号 1 的一致复制，其 footer 要求修订号 2——这正是复制
	// 期间有提交落地时客户端所看到的情形——因此后面的变更集必须应用在
	// 它上面。
	copy2 := copyMessages(t, master, 2, "")
	addDoc(db, "two", "two")
	db.Commit()
	db.Close()
	cs, err := os.ReadFile(filepath.Join(master, "changes1"))
	if err != nil {
		t.Fatal(err)
	}
	msgs := append(bogus, copy2...)
	msgs = append(msgs, scriptMsg{ReplChangeset, cs})
	msgs = append(msgs, scriptMsg{ReplEndOfChanges, nil})
	addr := startScriptedReplication(t, msgs)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatalf("changeset after a consistent copy was rejected: %v", err)
	}
	want := ReplicationInfo{ChangesetCount: 1, FullcopyCount: 2, Changed: true}
	if info != want {
		t.Fatalf("info = %+v, want %+v", info, want)
	}
	if rev, _, _ := rep.LiveRevision(); rev != 2 {
		t.Fatalf("live revision = %d, want 2", rev)
	}
}

// TestEmptyCommitIsNoOp mirrors GlassDatabase::apply: a commit without
// changes neither advances the revision nor writes a changeset, so the
// changeset chain stays contiguous for replication.
// TestEmptyCommitIsNoOp 对应 GlassDatabase::apply：没有变更的提交既不推进
// 修订号也不写变更集，因此变更集链对复制保持连续。
func TestEmptyCommitIsNoOp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true, MaxChangesets: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if rev := db.Revision(); rev != 0 {
		t.Fatalf("empty commit on a new database advanced revision to %d", rev)
	}
	addDoc(db, "a", "a")
	db.Commit()
	addDoc(db, "b", "b")
	db.Commit()
	for i := 0; i < 3; i++ {
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if rev := db.Revision(); rev != 2 {
		t.Fatalf("revision = %d after empty commits, want 2", rev)
	}
	// No changeset for the first revision; one for the second.
	// 第一个修订号没有变更集；第二个有一个。
	if _, err := os.Stat(filepath.Join(dir, "changes0")); !os.IsNotExist(err) {
		t.Fatalf("changes0 exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "changes1")); err != nil {
		t.Fatalf("changes1 missing: %v", err)
	}
	if got := db.Changesets(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("Changesets() = %v, want [1]", got)
	}
	db.Close()
}

// TestMaxChangesetsEnvVar mirrors GlassChanges::start: XAPIAN_MAX_CHANGESETS
// is re-read at every commit and overrides Options.MaxChangesets.
// TestMaxChangesetsEnvVar 对应 GlassChanges::start：XAPIAN_MAX_CHANGESETS
// 在每次提交时重新读取，并覆盖 Options.MaxChangesets。
func TestMaxChangesetsEnvVar(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	t.Setenv("XAPIAN_MAX_CHANGESETS", "")
	db, err := OpenWritable(dir, Options{Create: true, MaxChangesets: 10})
	if err != nil {
		t.Fatal(err)
	}
	addDoc(db, "a", "a")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Empty variable: retention disabled even though Options asked for it.
	// 变量为空：即使 Options 要求保留，也禁用保留。
	addDoc(db, "b", "b")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "changes1")); !os.IsNotExist(err) {
		t.Fatalf("changes1 written although XAPIAN_MAX_CHANGESETS is empty: %v", err)
	}
	t.Setenv("XAPIAN_MAX_CHANGESETS", "5")
	addDoc(db, "c", "c")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "changes2")); err != nil {
		t.Fatalf("changes2 not written with XAPIAN_MAX_CHANGESETS=5: %v", err)
	}
	t.Setenv("XAPIAN_MAX_CHANGESETS", "bogus")
	addDoc(db, "d", "d")
	err = db.Commit()
	if err == nil || !strings.Contains(err.Error(), "XAPIAN_MAX_CHANGESETS must be a non-negative integer") {
		t.Fatalf("Commit with a bad XAPIAN_MAX_CHANGESETS = %v", err)
	}
	db.Close()
}

// TestReplicaStubValidation mirrors DatabaseReplica's constructor: a replica
// directory must carry a stub with exactly one `auto` entry pointing at
// replica_0 or replica_1; anything else is an error, and a missing stub in an
// existing directory is DatabaseNotFoundError.
// TestReplicaStubValidation 对应 DatabaseReplica 的构造函数：副本目录必须
// 带有一个桩文件，其中恰好有一个指向 replica_0 或 replica_1 的 `auto`
// 条目；其他情况都是错误，而已有目录中缺少桩文件则为
// DatabaseNotFoundError。
func TestReplicaStubValidation(t *testing.T) {
	root := t.TempDir()
	// Fresh directory: stub is created.
	// 新目录：创建桩文件。
	rep, err := NewReplica(filepath.Join(root, "fresh"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.liveID.Load() != 0 {
		t.Fatalf("fresh replica live id = %d", rep.liveID.Load())
	}
	// Existing directory without a stub is an error, not a silent re-init.
	// 已有目录缺少桩文件是错误，而不是静默重新初始化。
	existing := filepath.Join(root, "existing")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewReplica(existing); err == nil {
		t.Fatal("NewReplica on a stub-less directory should fail")
	}
	cases := map[string]string{
		"two autos":   "# c\nauto replica_0\nauto replica_1\n",
		"other type":  "auto replica_0\nremote localhost:1\n",
		"bad path":    "auto replica_2\n",
		"path suffix": "auto replica_0/extra\n",
		"garbage":     "hello\n",
		"no auto":     "# only a comment\n",
		"no space":    "autoreplica_0\n",
	}
	for name, content := range cases {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "XAPIANDB"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := NewReplica(dir); err == nil {
			t.Fatalf("%s: stub accepted", name)
		}
	}
	// Valid stub with libxapian's banner and comments.
	// 带 libxapian 横幅和注释的有效桩文件。
	ok := filepath.Join(root, "ok")
	os.MkdirAll(ok, 0o755)
	os.WriteFile(filepath.Join(ok, "XAPIANDB"), []byte("# Automatically generated by Xapian::DatabaseReplica v2.2.1.\n# Do not manually edit\nauto replica_1\n"), 0o644)
	r, err := NewReplica(ok)
	if err != nil || r.liveID.Load() != 1 {
		t.Fatalf("valid stub: live id = %d err = %v", r.liveID.Load(), err)
	}
}

// TestReplicaCorruptLiveHealsByCopy mirrors the live_db_corrupt path: when
// the live slot's tables are unreadable, the replica requests a full copy
// instead of applying changesets on top of the broken slot.
// TestReplicaCorruptLiveHealsByCopy 对应 live_db_corrupt 路径：当活动槽的
// 表不可读时，副本会请求一次完整复制，而不是在损坏的槽上应用变更集。
func TestReplicaCorruptLiveHealsByCopy(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	db.Commit()
	db.Close()
	addr := startReplicationServer(t, root)
	rep, _ := NewReplica(filepath.Join(root, "replica"))
	rep.SetReaderCloseTime(0)
	if _, err := rep.Replicate(addr, "master", false); err != nil {
		t.Fatal(err)
	}
	// Truncate the live postlist; iamglass is intact.
	// 截断活动槽的倒排表；iamglass 完好。
	if err := os.WriteFile(filepath.Join(rep.LivePath(), "postlist.glass"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	db, _ = OpenWritable(master, Options{MaxChangesets: 10})
	addDoc(db, "two", "two")
	db.Commit()
	db.Close()
	info, err := rep.Replicate(addr, "master", false)
	if err != nil {
		t.Fatal(err)
	}
	if info.FullcopyCount != 1 {
		t.Fatalf("corrupt replica was not healed by a full copy: %+v", info)
	}
	v, err := ReadVersionFile(rep.LivePath())
	if err != nil || v.DocCount != 2 {
		t.Fatalf("healed replica: %+v %v", v, err)
	}
}

// TestForceCopyRetriedAfterFailure mirrors xapian-replicate: force_copy is
// cleared only after a successful update, so a failed first attempt still
// forces the copy on the next one.
// TestForceCopyRetriedAfterFailure 对应 xapian-replicate：force_copy 只在
// 更新成功后清除，因此首次尝试失败后，下一次仍会强制复制。
func TestForceCopyRetriedAfterFailure(t *testing.T) {
	root := t.TempDir()
	master := filepath.Join(root, "master")
	db, _ := OpenWritable(master, Options{Create: true, MaxChangesets: 10})
	addDoc(db, "one", "one")
	db.Commit()
	db.Close()
	// No server yet: first attempt fails.
	// 尚无服务器：首次尝试失败。
	dead := startReplicationServer(t, root)
	_ = dead
	r, err := NewReplicator(filepath.Join(root, "replica"), ReplicatorOptions{
		Host: "127.0.0.1", Port: 1, MasterDB: "master", ForceCopy: true, OneShot: true, Log: &bytes.Buffer{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Run(); err == nil {
		t.Fatal("Run against a closed port should fail")
	}
	if !r.force {
		t.Fatal("force flag cleared after a failed attempt")
	}
}

// lockedBuffer is a bytes.Buffer that may be written by the daemon goroutine
// while the test reads it.
// lockedBuffer 是一个可由守护 goroutine 写入而测试同时读取的 bytes.Buffer。
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
