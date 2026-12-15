package sipgo

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/emiago/sipgo/siptest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reAckDialog answers the INVITE with a 200 and retransmits it twice, T1
// apart, as a UAS does while no ACK arrives. It returns the answered session
// and a function reporting the destination of every ACK written so far.
func reAckDialog(t *testing.T) (*DialogClientSession, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var dests []string
	client := testClientResponder(t, func(req *sip.Request, w *siptest.ClientTxResponder) {
		if req.IsAck() {
			mu.Lock()
			dests = append(dests, req.Destination())
			mu.Unlock()
			return
		}
		res := sip.NewResponseFromRequest(req, 200, "OK", nil)
		w.Receive(res)
		time.Sleep(sip.T1)
		w.Receive(res)
		time.Sleep(sip.T1)
		w.Receive(res)
	})
	dua := DialogUA{Client: client}
	d, err := dua.Invite(context.TODO(), sip.Uri{User: "test", Host: "localhost"}, nil)
	require.NoError(t, err)
	require.NoError(t, d.WaitAnswer(context.TODO(), AnswerOptions{}))
	return d, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), dests...)
	}
}

// A 2xx is retransmitted because its ACK did not arrive, so the next hop the
// ACK went to may be gone: with a retransmit destination picker every re-ACK
// is re-picked (attempt 1, 2, ...), and the ACK as first sent is untouched.
func TestReAckUsesRetransmitDestination(t *testing.T) {
	d, sent := reAckDialog(t)

	ack := newAckRequestUAC(d.InviteRequest, d.InviteResponse, nil)
	ack.SetDestination("10.0.0.1:5065")
	ack.SetRetransmitDestination(func(attempt int) string {
		return map[int]string{1: "10.0.0.2:5065", 2: "10.0.0.3:5065"}[attempt]
	})
	require.NoError(t, d.WriteAck(context.TODO(), ack))

	require.Eventually(t, func() bool { return len(sent()) == 3 }, 4*sip.T1, 10*time.Millisecond)
	assert.Equal(t, []string{"10.0.0.1:5065", "10.0.0.2:5065", "10.0.0.3:5065"}, sent())
	assert.Equal(t, "10.0.0.1:5065", ack.Destination(), "the ACK as first sent is never modified")
	assert.Equal(t, sip.DialogStateConfirmed, d.LoadState())
}

// A picker answering "" keeps the previous re-ACK destination.
func TestReAckRetransmitDestinationEmptyKeepsDestination(t *testing.T) {
	d, sent := reAckDialog(t)

	ack := newAckRequestUAC(d.InviteRequest, d.InviteResponse, nil)
	ack.SetDestination("10.0.0.1:5065")
	ack.SetRetransmitDestination(func(attempt int) string {
		if attempt == 1 {
			return "10.0.0.2:5065"
		}
		return ""
	})
	require.NoError(t, d.WriteAck(context.TODO(), ack))

	require.Eventually(t, func() bool { return len(sent()) == 3 }, 4*sip.T1, 10*time.Millisecond)
	assert.Equal(t, []string{"10.0.0.1:5065", "10.0.0.2:5065", "10.0.0.2:5065"}, sent())
}

// A pick that is not an IP literal is never written: the re-ACK fails like a
// write error and ends the dialog with that cause.
func TestReAckNonIPRetransmitDestinationFails(t *testing.T) {
	d, sent := reAckDialog(t)

	ack := newAckRequestUAC(d.InviteRequest, d.InviteResponse, nil)
	ack.SetDestination("10.0.0.1:5065")
	ack.SetRetransmitDestination(func(int) string { return "lb.example.test:5065" })
	require.NoError(t, d.WriteAck(context.TODO(), ack))

	select {
	case <-d.Context().Done():
	case <-time.After(4 * sip.T1):
		t.Fatal("dialog not ended by a non-IP re-ACK destination")
	}
	assert.ErrorContains(t, context.Cause(d.Context()), "not an ip:port")
	time.Sleep(2 * sip.T1)
	assert.Equal(t, []string{"10.0.0.1:5065"}, sent(), "only the first ACK is written")
}
