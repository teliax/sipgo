package sip

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// readRequest reads datagrams from peer until one parses as a request with the
// given method, or the deadline passes.
func readRequest(t *testing.T, peer net.PacketConn, method RequestMethod, wait time.Duration) (*Request, net.Addr) {
	t.Helper()
	deadline := time.Now().Add(wait)
	buf := make([]byte, 65535)
	for {
		require.NoError(t, peer.SetReadDeadline(deadline))
		n, src, err := peer.ReadFrom(buf)
		if err != nil {
			t.Fatalf("peer %s: no %s within %s: %v", peer.LocalAddr(), method, wait, err)
		}
		msg, err := ParseMessage(append([]byte(nil), buf[:n]...))
		if err != nil {
			continue
		}
		if req, ok := msg.(*Request); ok && req.Method == method {
			return req, src
		}
	}
}

func listenPeers(t *testing.T, n int) []net.PacketConn {
	t.Helper()
	peers := make([]net.PacketConn, n)
	for i := range peers {
		p, err := net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { p.Close() })
		peers[i] = p
	}
	return peers
}

// These tests run on the package's timers as they stand (T1 500 ms by
// default: retransmissions at 0.5 s, 1.5 s, 3.5 s). They do not call
// SetTimers: it writes unsynchronised globals that transactions left running
// by other tests still read, which the race detector reports.
const retransmitWait = 4 * time.Second

// picker returns peers[attempt] (the last peer past the end) and records the
// attempts it was called with.
type picker struct {
	mu       sync.Mutex
	peers    []net.PacketConn
	attempts []int
}

func (p *picker) pick(attempt int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attempts = append(p.attempts, attempt)
	i := attempt
	if i >= len(p.peers) {
		i = len(p.peers) - 1
	}
	return p.peers[i].LocalAddr().String()
}

func (p *picker) seen() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.attempts...)
}

func testInvite(t *testing.T, dest, callID string) *Request {
	return testCreateMessage(t, []string{
		"INVITE sip:bob@" + dest + " SIP/2.0",
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=" + GenerateBranch(),
		"From: <sip:alice@127.0.0.1>;tag=repick",
		"To: <sip:bob@" + dest + ">",
		"Call-ID: " + callID,
		"CSeq: 1 INVITE",
		"Content-Length: 0",
		"",
		"",
	}).(*Request)
}

func TestResendUsesRetransmitDestination(t *testing.T) {
	peers := listenPeers(t, 3)

	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	first := peers[0].LocalAddr().String()
	req := testInvite(t, first, "repick-resend")
	req.SetDestination(first)
	pk := &picker{peers: peers}
	req.SetRetransmitDestination(pk.pick)

	tx, err := txl.Request(context.Background(), req)
	require.NoError(t, err)
	defer tx.Terminate()

	// The first send goes to the request's own destination, each
	// retransmission to the picked one.
	readRequest(t, peers[0], INVITE, retransmitWait)
	readRequest(t, peers[1], INVITE, retransmitWait)
	inv, src := readRequest(t, peers[2], INVITE, retransmitWait)

	seen := pk.seen()
	require.GreaterOrEqual(t, len(seen), 2)
	require.Equal(t, 1, seen[0], "attempt starts at 1")
	require.Equal(t, 2, seen[1])

	// The caller's request is not rewritten by the transaction.
	require.Equal(t, first, req.Destination())

	// A final non-2xx from the re-picked destination is ACKed there.
	busy := NewResponseFromRequest(inv, StatusBusyHere, "Busy Here", nil)
	busy.To().Params.Add("tag", "peer2")
	_, err = peers[2].WriteTo([]byte(busy.String()), src)
	require.NoError(t, err)

	select {
	case res := <-tx.Responses():
		require.Equal(t, StatusBusyHere, res.StatusCode)
	case <-time.After(retransmitWait):
		t.Fatal("486 not delivered")
	}
	readRequest(t, peers[2], ACK, retransmitWait)
}

func TestCancelInheritsRetransmitDestination(t *testing.T) {
	peers := listenPeers(t, 2)
	first := peers[0].LocalAddr().String()

	invite := testInvite(t, first, "repick-cancel")
	invite.SetDestination(first)
	pk := &picker{peers: peers}
	invite.SetRetransmitDestination(pk.pick)

	// Every request built from the INVITE carries the picker.
	cancel := newCancelRequest(invite)
	require.NotNil(t, cancel.RetransmitDestination(), "CANCEL")
	require.Equal(t, peers[1].LocalAddr().String(), cancel.RetransmitDestination()(1))

	resp := NewResponseFromRequest(invite, StatusBusyHere, "Busy Here", nil)
	ack := newAckRequestNon2xx(invite, resp, nil)
	require.NotNil(t, ack.RetransmitDestination(), "non-2xx ACK")

	require.NotNil(t, invite.Clone().RetransmitDestination(), "Clone")

	// And the CANCEL's own retransmissions follow it.
	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	tx, err := txl.Request(context.Background(), cancel)
	require.NoError(t, err)
	defer tx.Terminate()

	readRequest(t, peers[0], CANCEL, retransmitWait)
	readRequest(t, peers[1], CANCEL, retransmitWait)
}

// A request without a picker retransmits to its first destination, as before.
func TestResendWithoutRetransmitDestinationUnchanged(t *testing.T) {
	peers := listenPeers(t, 1)
	first := peers[0].LocalAddr().String()

	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	req := testInvite(t, first, "repick-none")
	req.SetDestination(first)
	tx, err := txl.Request(context.Background(), req)
	require.NoError(t, err)
	defer tx.Terminate()

	readRequest(t, peers[0], INVITE, retransmitWait)
	readRequest(t, peers[0], INVITE, retransmitWait)
}

// A picker that has nothing to offer ("") leaves the destination as it was.
func TestResendRetransmitDestinationEmptyKeepsDestination(t *testing.T) {
	peers := listenPeers(t, 1)
	first := peers[0].LocalAddr().String()

	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	req := testInvite(t, first, "repick-empty")
	req.SetDestination(first)
	req.SetRetransmitDestination(func(int) string { return "" })
	tx, err := txl.Request(context.Background(), req)
	require.NoError(t, err)
	defer tx.Terminate()

	readRequest(t, peers[0], INVITE, retransmitWait)
	readRequest(t, peers[0], INVITE, retransmitWait)
}

// A pick that is not an IP literal is never written: no name resolution is
// done on the retransmission path, so the transaction fails with a transport
// error after the first send, and nothing more reaches the first destination.
func TestResendNonIPRetransmitDestinationFailsTransaction(t *testing.T) {
	peers := listenPeers(t, 1)
	first := peers[0].LocalAddr().String()

	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	req := testInvite(t, first, "repick-non-ip")
	req.SetDestination(first)
	req.SetRetransmitDestination(func(int) string { return "lb.example.test:5065" })
	tx, err := txl.Request(context.Background(), req)
	require.NoError(t, err)
	defer tx.Terminate()

	readRequest(t, peers[0], INVITE, retransmitWait)
	select {
	case <-tx.Done():
	case <-time.After(retransmitWait):
		t.Fatal("transaction not failed by a non-IP retransmit destination")
	}
	require.ErrorIs(t, tx.Err(), ErrTransactionTransport)
	require.ErrorContains(t, tx.Err(), "not an ip:port")

	require.NoError(t, peers[0].SetReadDeadline(time.Now().Add(1500*time.Millisecond)))
	buf := make([]byte, 65535)
	if n, _, err := peers[0].ReadFrom(buf); err == nil {
		t.Fatalf("a retransmission was written after the non-IP pick: %q", buf[:n])
	}
}
