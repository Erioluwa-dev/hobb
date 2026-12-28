package main

import (
	"net"
	"os"
	"slices"
	"testing"
	"time"
)

// The real readers, against this test process and a connection to itself.
func TestEndKillReadersSeeThisProcess(t *testing.T) {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	port := uint32(l.Addr().(*net.TCPAddr).Port)
	client, err := net.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Skip(err)
	}
	defer client.Close()
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	conns, err := tcpTable()
	if err != nil {
		t.Fatal(err)
	}
	me := int32(os.Getpid())
	if connectedTo([]int32{me}, []uint32{port}, conns) {
		t.Error("a connection between members counts as use")
	}
	if !connectedTo([]int32{me + 1}, []uint32{port}, conns) {
		t.Error("a client outside the group is not seen")
	}
	if !slices.ContainsFunc(conns, func(c tcpConn) bool { return c.Pid == me && c.Status == "LISTEN" }) {
		t.Error("own listener not seen")
	}

	before, err := cpuUsed(me)
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
	}
	if after, err := cpuUsed(me); err != nil || after <= before {
		t.Errorf("CPU time did not grow: %v then %v (%v)", before, after, err)
	}
	if programName(me) == "" {
		t.Error("own program name not read")
	}
}
