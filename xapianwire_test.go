package xapian

import (
	"fmt"
	"math"
	"net"
	"path/filepath"
	"testing"
	"time"
)

// startWireServer serves db on a loopback TCP listener in the background and
// returns its address.
// startWireServer 在后台通过回环 TCP 监听器为 db 提供服务，并返回其地址。
func startWireServer(t *testing.T, db *Database) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = ServeXapianWire(db, c) }()
		}
	}()
	return ln.Addr().String()
}

func wireTestDB(t *testing.T) *Database {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "wire.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"xapian search engine", "golang xapian xapian binding",
		"xapian search engine library", "golang xapian search", "library engine", "xapian"} {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		tg.SetDocument(doc)
		if err := tg.IndexText(text, 1); err != nil {
			t.Fatal(err)
		}
		doc.SetData(text)
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	rdb, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

// TestXapianWireClientAgainstWireServer round-trips the Xapian wire protocol
// between this package's own client and server, checking that a remote query
// yields exactly the local result set (weights included).
// TestXapianWireClientAgainstWireServer 在本包自己的客户端与服务端之间对 Xapian 线路协议做往返测试，检查远程查询产生的结果集与本地完全一致（包括权重）。
func TestXapianWireClientAgainstWireServer(t *testing.T) {
	local := wireTestDB(t)
	addr := startWireServer(t, local)
	host, port, _ := net.SplitHostPort(addr)
	remote, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()

	if n, _ := remote.DocCount(); n != 6 {
		t.Fatalf("remote doccount = %d, want 6", n)
	}
	// The same query evaluated locally and over the wire.
	// 分别在本地和通过线路求值同一个查询。
	for _, qs := range []string{"xapian", "xapian AND search", "xapian OR golang",
		"xapian AND_NOT engine", "\"xapian search\"", "eng*"} {
		qp, _ := NewQueryParser()
		qp.SetDatabase(local)
		q, err := qp.Parse(qs, FlagDefault|FlagWildcard|FlagPhrase)
		if err != nil {
			t.Fatal(err)
		}
		qp.Close()
		localEnq, _ := NewEnquire(local)
		localEnq.SetQuery(q)
		localMs, err := localEnq.GetMSet(0, 10)
		if err != nil {
			t.Fatal(err)
		}
		remoteEnq, _ := NewEnquire(remote)
		remoteEnq.SetQuery(q)
		remoteMs, err := remoteEnq.GetMSet(0, 10)
		if err != nil {
			t.Fatalf("remote query %q: %v", qs, err)
		}
		checkMSet(t, remoteMs, resultsOf(t, localMs))
		if remoteMs.GetMatchesEstimated() != localMs.GetMatchesEstimated() {
			t.Fatalf("query %q: remote est = %d, local %d", qs, remoteMs.GetMatchesEstimated(), localMs.GetMatchesEstimated())
		}
		localMs.Close()
		remoteMs.Close()
		localEnq.Close()
		remoteEnq.Close()
		q.Close()
	}

	// Storage-level reads.
	// 存储层读取。
	if ti, ok := remote.st.TermInfo("xapian"); !ok || ti.DocFreq != 5 || ti.TotalWdf != 6 {
		t.Fatalf("remote TermInfo(xapian) = %+v, %v", ti, ok)
	}
	posts, err := remote.st.Postings("xapian")
	if err != nil || len(posts) != 5 || posts[1].DocID != 2 || posts[1].Wdf != 2 {
		t.Fatalf("remote Postings(xapian) = %+v, %v", posts, err)
	}
	terms := remote.st.AllTerms()
	if len(terms) != 6 || terms[0] != "binding" {
		t.Fatalf("remote AllTerms() = %v", terms)
	}
	rec, err := remote.st.GetDoc(2)
	if err != nil || rec == nil || rec.Data != "golang xapian xapian binding" || rec.DocLen != 4 {
		t.Fatalf("remote GetDoc(2) = %+v, %v", rec, err)
	}
	if _, err := remote.GetDocument(99); !IsTypeError(err, "DocNotFoundError") {
		t.Fatalf("GetDocument(99) error = %v, want DocNotFoundError", err)
	}
	pos, err := remote.st.(*wireRemoteStorage).Positions(2, "xapian")
	if err != nil || len(pos) != 2 || pos[0] != 2 || pos[1] != 3 {
		t.Fatalf("remote Positions(2, xapian) = %v, %v", pos, err)
	}
	dt, err := remote.st.(*wireRemoteStorage).DocTerms(2)
	if err != nil || len(dt) != 3 || dt[0].Term != "binding" {
		t.Fatalf("remote DocTerms(2) = %+v, %v", dt, err)
	}
}

func resultsOf(t *testing.T, ms *MSet) []wantHit {
	t.Helper()
	out := make([]wantHit, ms.Len())
	for i := range out {
		r, err := ms.Item(i)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = wantHit{Doc: r.DocID, Weight: r.Weight}
	}
	return out
}

func atoiPort(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// TestXapianWireWritable exercises the write messages over the wire.
// TestXapianWireWritable 通过线路练习写入消息。
func TestXapianWireWritable(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wire-w.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	addr := startWireServer(t, db)
	host, port, _ := net.SplitHostPort(addr)
	remote, err := OpenRemoteXapianWritable(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := NewDocument()
	doc.AddTerm("hello", 1)
	doc.SetData("world")
	id, err := remote.AddDocument(doc)
	if err != nil || id != 1 {
		t.Fatalf("remote AddDocument = %d, %v", id, err)
	}
	if err := remote.Commit(); err != nil {
		t.Fatal(err)
	}
	if n, _ := db.DocCount(); n != 1 {
		t.Fatalf("server doccount after remote add = %d", n)
	}
	// Reopen a second read-only handle to see the committed document.
	// 重新打开第二个只读句柄以查看已提交的文档。
	ro, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.GetDocument(1); err != nil {
		t.Fatalf("GetDocument(1) after remote add: %v", err)
	}
	remote.Close()
}

// TestXapianWireReadOnlyRejectsWrites checks the server's read-only guard.
// TestXapianWireReadOnlyRejectsWrites 检查服务端的只读保护。
func TestXapianWireReadOnlyRejectsWrites(t *testing.T) {
	local := wireTestDB(t)
	addr := startWireServer(t, local)
	host, port, _ := net.SplitHostPort(addr)
	if _, err := OpenRemoteXapianWritable(host, atoiPort(port)); !IsTypeError(err, "InvalidOperationError") {
		t.Fatalf("OpenRemoteXapianWritable on read-only server: err = %v, want InvalidOperationError", err)
	}
}

// TestWireServerPerConnectionHandles: with the TCP server, one client's
// Reopen (after a writer committed) must not disturb another client that is
// querying at the same time, and the reopening client must see the new
// documents.  Run with -race.
// TestWireServerPerConnectionHandles：在 TCP 服务端中，一个客户端在写者提交后执行 Reopen，不能干扰另一个正在同时查询的客户端，而且重新打开的客户端必须看到新文档。使用 -race 运行。
func TestWireServerPerConnectionHandles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "live.glass")
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if _, err := w.AddDocument(wireDoc(t, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	local, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	addr := startWireServer(t, local)
	host, port, _ := net.SplitHostPort(addr)
	a, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		// Client b keeps querying while client a reopens.
		// 客户端 b 在客户端 a 重新打开期间持续查询。
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if n, _ := b.DocCount(); n != 5 {
				done <- fmt.Errorf("client b saw doccount %d, want 5", n)
				return
			}
		}
	}()
	for i := 6; i <= 12; i++ {
		if _, err := w.AddDocument(wireDoc(t, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	if changed, err := a.Reopen(); err != nil || !changed {
		t.Fatalf("client a reopen: changed=%v err=%v", changed, err)
	}
	if n, _ := a.DocCount(); n != 12 {
		t.Fatalf("client a doccount after reopen = %d, want 12", n)
	}
	if n, _ := b.DocCount(); n != 5 {
		t.Fatalf("client b doccount before its own reopen = %d, want 5", n)
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.Close()
}

func wireDoc(t *testing.T, i int) *Document {
	t.Helper()
	doc, _ := NewDocument()
	if err := doc.AddTerm(fmt.Sprintf("doc%d", i), 1); err != nil {
		t.Fatal(err)
	}
	if err := doc.AddTerm("common", 1); err != nil {
		t.Fatal(err)
	}
	if err := doc.SetData(fmt.Sprintf("doc %d", i)); err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestWireServerUpdateCarriesUUIDAndMetadata: REPLY_UPDATE ends with the
// database uuid (libxapian appends it) and MSG_GETMETADATA returns stored
// metadata.
// TestWireServerUpdateCarriesUUIDAndMetadata：REPLY_UPDATE 以数据库 uuid 结尾（libxapian 会追加它），并且 MSG_GETMETADATA 返回已存储的元数据。
func TestWireServerUpdateCarriesUUIDAndMetadata(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "meta.glass")
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.AddDocument(wireDoc(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	uuid := w.UUID()
	if len(uuid) != 36 {
		t.Fatalf("uuid = %q", uuid)
	}
	local, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	addr := startWireServer(t, local)
	host, port, _ := net.SplitHostPort(addr)
	remote, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	if got := remote.UUID(); got != uuid {
		t.Fatalf("remote uuid = %q, want %q", got, uuid)
	}
	if got := remote.Metadata("nope"); got != "" {
		t.Fatalf("unset metadata = %q", got)
	}
}

// TestWireCollapseAndCutoffRoundTrip: collapsing and cutoffs produce the
// same hits (and collapse counts) locally and over the wire.
// TestWireCollapseAndCutoffRoundTrip：折叠和截断在本地与通过线路产生相同的命中（以及折叠计数）。
func TestWireCollapseAndCutoffRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "collapse.glass")
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 7; i++ {
		doc, _ := NewDocument()
		if err := doc.AddTerm("hit", uint32(8-i)); err != nil {
			t.Fatal(err)
		}
		if g := map[int]string{1: "a", 2: "a", 3: "b", 4: "c", 5: "a"}[i]; g != "" {
			doc.AddValue(0, g)
		}
		if _, err := w.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	local, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	addr := startWireServer(t, local)
	host, port, _ := net.SplitHostPort(addr)
	remote, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	qp, _ := NewQueryParser()
	q, _ := qp.Parse("hit", 0)
	run := func(db *Database, collapse uint, percent int) *MSet {
		enq, _ := NewEnquire(db)
		enq.SetQuery(q)
		if collapse > 0 {
			enq.SetCollapseKey(0, collapse)
		}
		if percent > 0 {
			enq.SetCutoff(percent, 0)
		}
		ms, err := enq.GetMSet(0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return ms
	}
	for _, c := range []struct {
		collapse uint
		percent  int
	}{{1, 0}, {2, 0}, {0, 60}, {1, 60}} {
		l, r := run(local, c.collapse, c.percent), run(remote, c.collapse, c.percent)
		if l.Len() != r.Len() {
			t.Fatalf("collapse=%d percent=%d: local %d hits, remote %d", c.collapse, c.percent, l.Len(), r.Len())
		}
		for i := 0; i < l.Len(); i++ {
			a, _ := l.Item(i)
			b, _ := r.Item(i)
			if a.DocID != b.DocID || a.CollapseCount != b.CollapseCount || math.Abs(a.Weight-b.Weight) > 1e-9 {
				t.Fatalf("hit %d: local %+v remote %+v", i, a, b)
			}
		}
		if l.GetUncollapsedMatchesEstimated() != r.GetUncollapsedMatchesEstimated() {
			t.Fatalf("uncollapsed: local %d remote %d", l.GetUncollapsedMatchesEstimated(), r.GetUncollapsedMatchesEstimated())
		}
	}
}

// TestWireServerWritableUpgrade checks the xapian-tcpsrv semantics for
// writable servers: every connection starts read-only, MSG_WRITEACCESS
// upgrades only that connection's handle, and the on-disk lock makes a
// second concurrent writer fail with DatabaseLockError.
// TestWireServerWritableUpgrade 检查可写服务端符合 xapian-tcpsrv 的语义：每个连接开始时都是只读的，MSG_WRITEACCESS 只升级该连接的句柄，并且磁盘锁会让第二个并发写者以 DatabaseLockError 失败。
func TestWireServerWritableUpgrade(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rw.glass")
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := w.AddDocument(wireDoc(t, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	server, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	// ListenXapianWire takes over (and closes) the writable handle.
	// ListenXapianWire 接管（并关闭）可写句柄。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	go ListenXapianWire(server, addr)
	// Wait for the listener.
	// 等待监听器就绪。
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	host, port, _ := net.SplitHostPort(addr)
	ro, err := OpenRemoteXapian(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if n, _ := ro.DocCount(); n != 3 {
		t.Fatalf("read-only connection doccount=%d", n)
	}
	writer, err := OpenRemoteXapianWritable(host, atoiPort(port))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.AddDocument(wireDoc(t, 4)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	// A second writer is refused by the on-disk lock.
	// 第二个写者会被磁盘锁拒绝。
	if second, err := OpenRemoteXapianWritable(host, atoiPort(port)); err == nil {
		second.Close()
		t.Fatal("second concurrent writer accepted")
	} else if !IsTypeError(err, "DatabaseLockError") {
		t.Fatalf("second writer: %v, want DatabaseLockError", err)
	}
	// Other read-only connections see the write after Reopen.
	// 其他只读连接在 Reopen 后能看到这次写入。
	if changed, err := ro.Reopen(); err != nil || !changed {
		t.Fatalf("read-only reopen: changed=%v err=%v", changed, err)
	}
	if n, _ := ro.DocCount(); n != 4 {
		t.Fatalf("read-only connection after reopen doccount=%d, want 4", n)
	}
}
