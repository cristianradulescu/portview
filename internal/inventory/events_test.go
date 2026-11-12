package inventory

import (
	"net/netip"
	"testing"

	"github.com/cristianradulescu/portview/internal/sockets"
)

func TestDiff(t *testing.T) {
	mk := func(port uint16, inode uint64) Entry {
		return Entry{Socket: sockets.Socket{Proto: sockets.TCP, Family: sockets.IPv4, State: sockets.StateListen,
			Local: netip.AddrPortFrom(netip.IPv4Unspecified(), port), Inode: inode, NetNS: 1}}
	}
	a, b, c := mk(22, 1), mk(80, 2), mk(443, 3)
	prev := &Snapshot{Entries: []Entry{a, b}}
	next := &Snapshot{Entries: []Entry{c, a}}
	// Same socket, new state: not an event (identity is the inode).
	moved := b
	moved.State = sockets.StateClose
	opened, closed := Diff(prev, next)
	if len(opened) != 1 || opened[0].Local.Port() != 443 || len(closed) != 1 || closed[0].Local.Port() != 80 {
		t.Errorf("opened %v closed %v", opened, closed)
	}
	if o, c := Diff(nil, next); o != nil || c != nil {
		t.Error("first snapshot must not produce events")
	}
	if o, c := Diff(&Snapshot{Entries: []Entry{b}}, &Snapshot{Entries: []Entry{moved}}); len(o)+len(c) != 0 {
		t.Errorf("state change reported as events: %v %v", o, c)
	}
}

// A connection closed by its process but still finishing in the kernel
// loses its file: the key changes, the socket does not.
func TestDiffOrphanedConnection(t *testing.T) {
	conn := Entry{Socket: sockets.Socket{Proto: sockets.TCP, Family: sockets.IPv4, State: sockets.StateEstablished,
		Local: netip.MustParseAddrPort("10.0.0.1:50000"), Remote: netip.MustParseAddrPort("10.0.0.2:443"), Inode: 7, NetNS: 1}}
	orphan := conn
	orphan.State, orphan.Inode = sockets.StateFinWait2, 0
	other := conn
	other.Remote, other.Inode = netip.MustParseAddrPort("10.0.0.3:443"), 0

	if o, c := Diff(&Snapshot{Entries: []Entry{conn}}, &Snapshot{Entries: []Entry{orphan}}); len(o)+len(c) != 0 {
		t.Errorf("orphaned connection reported as events: opened %v closed %v", o, c)
	}
	// A different tuple is a different socket.
	o, c := Diff(&Snapshot{Entries: []Entry{conn}}, &Snapshot{Entries: []Entry{other}})
	if len(o) != 1 || len(c) != 1 {
		t.Errorf("different tuples: opened %v closed %v", o, c)
	}
	// The orphan going away later is a close.
	if o, c := Diff(&Snapshot{Entries: []Entry{orphan}}, &Snapshot{}); len(o) != 0 || len(c) != 1 {
		t.Errorf("orphan gone: opened %v closed %v", o, c)
	}
}
