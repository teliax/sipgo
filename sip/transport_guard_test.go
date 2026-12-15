package sip

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var errGuardRefused = errors.New("guard: refused")

type guardCall struct {
	info TransportWriteProps
	msg  Message
}

// refuseRequestsGuard refuses every request and lets every response pass,
// recording each call.
func refuseRequestsGuard(calls chan<- guardCall) TransportWriteGuard {
	return func(info TransportWriteProps, msg Message) error {
		calls <- guardCall{info: info, msg: msg}
		if _, ok := msg.(*Request); ok {
			return errGuardRefused
		}
		return nil
	}
}

// expectNothing fails if the peer receives a datagram within wait.
func expectNothing(t *testing.T, peer net.PacketConn, wait time.Duration) {
	t.Helper()
	require.NoError(t, peer.SetReadDeadline(time.Now().Add(wait)))
	buf := make([]byte, 65535)
	n, _, err := peer.ReadFrom(buf)
	if err == nil {
		t.Fatalf("a refused message reached the peer: %q", buf[:n])
	}
	require.NoError(t, peer.SetReadDeadline(time.Time{}))
}

func TestWriteGuardRefusesBeforeWrite(t *testing.T) {
	t.Run("udp", func(t *testing.T) {
		calls := make(chan guardCall, 8)
		filtered := make(chan struct{}, 8)
		tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil,
			WithTransportLayerWriteGuard(refuseRequestsGuard(calls)),
			WithTransportLayerWriteFilter(func(TransportWriteProps, []byte) { filtered <- struct{}{} }),
		)
		defer tp.Close()

		peer, err := net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		defer peer.Close()

		req := NewRequest(OPTIONS, Uri{User: "x", Host: "127.0.0.1", Port: peer.LocalAddr().(*net.UDPAddr).Port})
		viaParams := NewParams()
		viaParams.Add("branch", GenerateBranch())
		req.AppendHeader(&ViaHeader{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: "UDP", Host: "127.0.0.1", Params: viaParams})
		req.AppendHeader(NewHeader("Call-ID", "write-guard-1"))
		req.AppendHeader(&CSeqHeader{SeqNo: 1, MethodName: OPTIONS})
		req.SetDestination(peer.LocalAddr().String())

		err = tp.WriteMsg(req)
		require.ErrorIs(t, err, errGuardRefused, "the guard's error is returned by WriteMsg")

		select {
		case c := <-calls:
			require.Equal(t, "udp", c.info.Transport)
			require.Equal(t, peer.LocalAddr().String(), c.info.RemoteAddr.String(), "guard sees the address that would be written to")
			require.NotNil(t, c.info.LocalAddr)
			_, isReq := c.msg.(*Request)
			require.True(t, isReq)
		case <-time.After(time.Second):
			t.Fatal("guard not called")
		}
		expectNothing(t, peer, 200*time.Millisecond)
		select {
		case <-filtered:
			t.Fatal("write filter must not see a refused message")
		default:
		}

		// A response reaches the guard as *Response and, allowed, is written.
		res := NewResponseFromRequest(req, StatusOK, "OK", nil)
		res.SetDestination(peer.LocalAddr().String())
		require.NoError(t, tp.WriteMsg(res))
		select {
		case c := <-calls:
			_, isRes := c.msg.(*Response)
			require.True(t, isRes, "responses reach the guard as *Response")
		case <-time.After(time.Second):
			t.Fatal("guard not called for the response")
		}
		buf := make([]byte, 65535)
		require.NoError(t, peer.SetReadDeadline(time.Now().Add(time.Second)))
		n, _, err := peer.ReadFrom(buf)
		require.NoError(t, err, "an allowed response is written")
		require.Contains(t, string(buf[:n]), "SIP/2.0 200 OK")
	})

	t.Run("client transaction treats a refusal as a transport error", func(t *testing.T) {
		calls := make(chan guardCall, 8)
		tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil,
			WithTransportLayerWriteGuard(refuseRequestsGuard(calls)),
		)
		txl := NewTransactionLayer(tp)
		defer tp.Close()
		defer txl.Close()

		peer, err := net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		defer peer.Close()
		peerAddr := peer.LocalAddr().String()

		req := testCreateMessage(t, []string{
			"INVITE sip:bob@" + peerAddr + " SIP/2.0",
			"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=" + GenerateBranch(),
			"From: <sip:alice@127.0.0.1>;tag=guard",
			"To: <sip:bob@" + peerAddr + ">",
			"Call-ID: write-guard-tx",
			"CSeq: 1 INVITE",
			"Content-Length: 0",
			"",
			"",
		}).(*Request)

		_, err = txl.Request(context.Background(), req)
		require.ErrorIs(t, err, ErrTransactionTransport)
		require.ErrorIs(t, err, errGuardRefused)
		expectNothing(t, peer, 200*time.Millisecond)
	})

	t.Run("tcp", func(t *testing.T) {
		calls := make(chan guardCall, 8)
		serverConn, clientConn := net.Pipe()
		defer serverConn.Close()
		defer clientConn.Close()
		conn := &TCPConnection{Conn: serverConn, refcount: 1, writeGuard: refuseRequestsGuard(calls)}

		// Drain the pipe so a write that does happen cannot block the test.
		read := make(chan struct{}, 1)
		go func() {
			buf := make([]byte, 65535)
			for {
				if _, err := clientConn.Read(buf); err != nil {
					return
				}
				select {
				case read <- struct{}{}:
				default:
				}
			}
		}()

		req := NewRequest(OPTIONS, Uri{User: "x", Host: "127.0.0.1", Port: 5060})
		req.AppendHeader(NewHeader("Call-ID", "write-guard-tcp"))
		require.ErrorIs(t, conn.WriteMsg(req), errGuardRefused)
		select {
		case c := <-calls:
			require.Equal(t, "tcp", c.info.Transport)
			require.Equal(t, serverConn.RemoteAddr(), c.info.RemoteAddr)
			require.Equal(t, serverConn.LocalAddr(), c.info.LocalAddr)
		case <-time.After(time.Second):
			t.Fatal("guard not called")
		}
		select {
		case <-read:
			t.Fatal("a refused request reached the TCP peer")
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("ws", func(t *testing.T) {
		calls := make(chan guardCall, 8)
		serverConn, clientConn := net.Pipe()
		defer serverConn.Close()
		defer clientConn.Close()
		conn := &WSConnection{Conn: serverConn, refcount: 1, writeGuard: refuseRequestsGuard(calls)}

		// Drain the pipe so a write that does happen cannot block the test.
		read := make(chan struct{}, 1)
		go func() {
			buf := make([]byte, 65535)
			for {
				if _, err := clientConn.Read(buf); err != nil {
					return
				}
				select {
				case read <- struct{}{}:
				default:
				}
			}
		}()

		req := NewRequest(OPTIONS, Uri{User: "x", Host: "127.0.0.1", Port: 5060})
		req.AppendHeader(NewHeader("Call-ID", "write-guard-ws"))
		require.ErrorIs(t, conn.WriteMsg(req), errGuardRefused)
		select {
		case c := <-calls:
			require.Equal(t, "ws", c.info.Transport)
		case <-time.After(time.Second):
			t.Fatal("guard not called")
		}
		select {
		case <-read:
			t.Fatal("a refused request reached the WS peer")
		case <-time.After(100 * time.Millisecond):
		}
	})
}
