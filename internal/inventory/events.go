package inventory

import (
	"slices"
	"time"
)

// EventKind says whether a socket appeared or disappeared.
type EventKind int

const (
	// Opened: the socket appeared since the previous refresh.
	Opened EventKind = iota
	// Closed: the socket disappeared since the previous refresh.
	Closed
)

func (k EventKind) String() string {
	if k == Closed {
		return "closed"
	}
	return "opened"
}

// Event is a socket appearing or disappearing between two snapshots.
// Sockets that open and close within one refresh interval are not seen.
type Event struct {
	// Seq numbers events in the order they were recorded.
	Seq  uint64
	Time time.Time
	Kind EventKind
	// Entry is the socket as last seen: in the snapshot where it appeared,
	// or the last one it was in before it closed.
	Entry Entry
	// Cmdline is the primary owner's command line, read when the event was
	// recorded (listening sockets only; "" when not read or unreadable).
	Cmdline string
}

// dropOrphaned removes the pairs of a closed socket with a file and an
// opened one without (inode 0) that share namespace and tuple.
func dropOrphaned(opened, closed []Entry) (o, c []Entry) {
	tuple := func(e *Entry) Key {
		return Key{NetNS: e.NetNS, Proto: e.Proto, Family: e.Family, Local: e.Local, Remote: e.Remote}
	}
	var fileless map[Key]bool
	for i := range opened {
		if opened[i].Inode == 0 {
			if fileless == nil {
				fileless = make(map[Key]bool)
			}
			fileless[tuple(&opened[i])] = true
		}
	}
	if fileless == nil {
		return opened, closed
	}
	orphaned := make(map[Key]bool)
	for i := range closed {
		// A listening socket has no peer: it cannot turn into a connection.
		if e := &closed[i]; e.Inode != 0 && !e.Listening() && fileless[tuple(e)] {
			orphaned[tuple(e)] = true
			continue
		}
		c = append(c, closed[i])
	}
	for i := range opened {
		if opened[i].Inode == 0 && orphaned[tuple(&opened[i])] {
			continue
		}
		o = append(o, opened[i])
	}
	return o, c
}

// Diff returns the sockets in next but not in prev (opened) and those in
// prev but not in next (closed), each in display order. Nothing is
// reported for the first snapshot (prev nil).
//
// A socket whose process closed it while the kernel still finishes the
// connection (FIN-WAIT, LAST-ACK, …) loses its file, so its Key changes
// from the inode to the tuple. That is one socket living on, not one
// closing and another opening: such pairs are not reported.
func Diff(prev, next *Snapshot) (opened, closed []Entry) {
	if prev == nil || next == nil {
		return nil, nil
	}
	have := func(es []Entry) map[Key]struct{} {
		m := make(map[Key]struct{}, len(es))
		for i := range es {
			m[es[i].Key()] = struct{}{}
		}
		return m
	}
	before, after := have(prev.Entries), have(next.Entries)
	for i := range next.Entries {
		if _, ok := before[next.Entries[i].Key()]; !ok {
			opened = append(opened, next.Entries[i])
		}
	}
	for i := range prev.Entries {
		if _, ok := after[prev.Entries[i].Key()]; !ok {
			closed = append(closed, prev.Entries[i])
		}
	}
	opened, closed = dropOrphaned(opened, closed)
	byOrder := func(a, b Entry) int {
		switch {
		case Less(&a, &b):
			return -1
		case Less(&b, &a):
			return 1
		}
		return 0
	}
	slices.SortStableFunc(opened, byOrder)
	slices.SortStableFunc(closed, byOrder)
	return opened, closed
}
