package xapian

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func buildRemoteTestDB(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs := []struct {
		data  string
		terms []string
		value string
	}{
		{"first alpha", []string{"alpha", "common"}, "x"},
		{"second beta", []string{"beta", "common"}, "y"},
		{"third alpha", []string{"alpha"}, "x"},
	}
	for _, d := range docs {
		doc, _ := NewDocument()
		doc.SetData(d.data)
		for _, term := range d.terms {
			doc.AddTerm(term, 1)
		}
		doc.AddValue(0, d.value)
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddSpelling("alpha", 5); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("beta", 3); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSynonym("alpha", "beta"); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	return dir
}

func openRemoteReadOnly(t *testing.T, dir string) *Database {
	t.Helper()
	db, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func testRemoteHandle(t *testing.T, rdb *Database) {
	t.Helper()
	n, err := rdb.DocCount()
	if err != nil || n != 3 {
		t.Fatalf("remote DocCount = %d, %v; want 3", n, err)
	}
	if rdb.Writable() {
		t.Fatal("remote database reported writable")
	}
	doc, err := rdb.GetDocument(1)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := doc.Data(); data != "first alpha" {
		t.Fatalf("remote doc data = %q", data)
	}
	if val, _ := doc.Value(0); val != "x" {
		t.Fatalf("remote doc value = %q", val)
	}
	if _, err := rdb.GetDocument(999); !IsTypeError(err, "DocNotFoundError") {
		t.Fatalf("remote missing doc error = %v, want DocNotFoundError", err)
	}
	// Query through the remote storage.
	//
	// 通过远程存储执行查询。
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(rdb)
	q, err := qp.Parse("alpha")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	enq, _ := NewEnquire(rdb)
	defer enq.Close()
	enq.SetQuery(q)
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()
	if ms.Len() != 2 {
		t.Fatalf("remote search alpha hits = %d, want 2", ms.Len())
	}
	sug, err := rdb.GetSpellingSuggestion("alph")
	if err != nil || sug != "alpha" {
		t.Fatalf("remote spelling suggestion = %q, %v; want alpha", sug, err)
	}
	syns, err := rdb.Synonyms("alpha")
	if err != nil || len(syns) != 1 || syns[0] != "beta" {
		t.Fatalf("remote synonyms = %v, %v", syns, err)
	}
	// Read-only enforcement.
	//
	// 只读性检查。
	if err := rdb.AddSpelling("x"); err != ErrReadOnly {
		t.Fatalf("remote AddSpelling = %v, want ErrReadOnly", err)
	}
	doc2, _ := NewDocument()
	if _, err := rdb.AddDocument(doc2); err != ErrReadOnly {
		t.Fatalf("remote AddDocument = %v, want ErrReadOnly", err)
	}
}

func TestRemoteTCP(t *testing.T) {
	dir := buildRemoteTestDB(t)
	sdb := openRemoteReadOnly(t, dir)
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
			go func(c net.Conn) {
				defer c.Close()
				ServeRemote(sdb, c)
			}(conn)
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	rdb, err := OpenRemoteTCP(addr.IP.String(), addr.Port, WithRemoteTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	testRemoteHandle(t, rdb)
	rdb.Close()
	rdb.Close()
	if _, err := rdb.DocCount(); err != ErrClosed {
		t.Fatalf("DocCount after Close = %v, want ErrClosed", err)
	}
}

func TestRemoteConnPipe(t *testing.T) {
	dir := buildRemoteTestDB(t)
	sdb := openRemoteReadOnly(t, dir)
	client, server := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- ServeRemote(sdb, server) }()
	rdb, err := OpenRemoteConn(client)
	if err != nil {
		t.Fatal(err)
	}
	testRemoteHandle(t, rdb)
	rdb.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeRemote did not return after client close")
	}
}

func TestRemoteProg(t *testing.T) {
	dir := buildRemoteTestDB(t)
	t.Setenv("GO_WANT_REMOTE_HELPER", "1")
	t.Setenv("GO_REMOTE_DB", dir)
	rdb, err := OpenRemoteProg(os.Args[0], []string{"-test.run=TestRemoteHelperProcess"})
	if err != nil {
		t.Fatal(err)
	}
	testRemoteHandle(t, rdb)
	rdb.Close()
}

// TestRemoteHelperProcess is not a normal test: when GO_WANT_REMOTE_HELPER=1
// it acts as the stdio server process spawned by OpenRemoteProg.
//
// TestRemoteHelperProcess 不是普通测试：当 GO_WANT_REMOTE_HELPER=1 时，
// 它充当由 OpenRemoteProg 启动的 stdio 服务器进程。
func TestRemoteHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_REMOTE_HELPER") != "1" {
		return
	}
	db, err := Open(os.Getenv("GO_REMOTE_DB"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "remote helper open:", err)
		os.Exit(2)
	}
	if err := ServeRemoteStdio(db); err != nil {
		fmt.Fprintln(os.Stderr, "remote helper serve:", err)
		os.Exit(3)
	}
	os.Exit(0)
}

func TestRemoteOptions(t *testing.T) {
	cfg := remoteConfigWith(nil)
	if cfg.timeout != defaultRemoteTimeout {
		t.Fatalf("default remote timeout = %v", cfg.timeout)
	}
	cfg = remoteConfigWith([]RemoteOption{WithRemoteTimeout(0), nil})
	if cfg.timeout != 0 {
		t.Fatalf("timeout option = %v", cfg.timeout)
	}
}
