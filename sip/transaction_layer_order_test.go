package sip

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestClientTxResponsesInArrivalOrder sends INVITE client transactions to a raw
// UDP peer that answers every INVITE with a 180 and a 200 written back to back.
// The transport reads them in that order, so the consumer of tx.Responses()
// must see the 180 before the 200 every time. Before responses were serialised
// per transaction, each one was handled on its own goroutine and the 200 could
// win the race to the transaction FSM, which then dropped the 180.
func TestClientTxResponsesInArrivalOrder(t *testing.T) {
	const transactions = 1000

	// Other tests in this package shrink the global timers to 1ms; with those a
	// loaded transaction can time out before its responses arrive.
	t1, t2, t4 := T1, T2, T4
	SetTimers(500*time.Millisecond, 4*time.Second, 5*time.Second)
	t.Cleanup(func() { SetTimers(t1, t2, t4) })

	peer, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer peer.Close()
	peerAddr := peer.LocalAddr().String()

	go func() {
		buf := make([]byte, 65535)
		for {
			n, src, err := peer.ReadFrom(buf)
			if err != nil {
				return
			}
			msg, err := ParseMessage(append([]byte(nil), buf[:n]...))
			if err != nil {
				continue
			}
			req, ok := msg.(*Request)
			if !ok || !req.IsInvite() {
				continue
			}
			ringing := NewResponseFromRequest(req, StatusRinging, "Ringing", nil)
			ok200 := NewResponseFromRequest(req, StatusOK, "OK", nil)
			ringing.To().Params.Add("tag", "peer")
			ok200.To().Params.Add("tag", "peer")
			// Back to back, 180 first.
			peer.WriteTo([]byte(ringing.String()), src)
			peer.WriteTo([]byte(ok200.String()), src)
		}
	}()

	tp := NewTransportLayer(net.DefaultResolver, NewParser(), nil)
	txl := NewTransactionLayer(tp, WithTransactionLayerUnhandledResponseHandler(func(*Response) {}))
	defer tp.Close()
	defer txl.Close()

	var (
		wg         sync.WaitGroup
		ringFirst  atomic.Int64
		okFirst    atomic.Int64
		incomplete atomic.Int64
		sem        = make(chan struct{}, 200)
	)
	for i := 0; i < transactions; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()

			req := testCreateMessage(t, []string{
				"INVITE sip:bob@" + peerAddr + " SIP/2.0",
				"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=" + GenerateBranch(),
				"From: <sip:alice@127.0.0.1>;tag=" + fmt.Sprintf("f%d", i),
				"To: <sip:bob@" + peerAddr + ">",
				"Call-ID: " + fmt.Sprintf("order-%d-%d", i, time.Now().UnixNano()),
				"CSeq: 1 INVITE",
				"Content-Length: 0",
				"",
				"",
			}).(*Request)

			tx, err := txl.Request(context.Background(), req)
			if err != nil {
				t.Errorf("tx %d: %v", i, err)
				return
			}
			defer tx.Terminate()

			timeout := time.After(5 * time.Second)
			var got []int
			for len(got) < 2 {
				select {
				case res := <-tx.Responses():
					got = append(got, res.StatusCode)
				case <-timeout:
					incomplete.Add(1)
					return
				}
			}
			// The 180 first, and then the 200 too: in order, nothing lost.
			if got[0] == StatusRinging && got[1] == StatusOK {
				ringFirst.Add(1)
			} else {
				okFirst.Add(1)
			}
		}(i)
	}
	wg.Wait()

	t.Logf("180 then 200: %d, out of order: %d, incomplete: %d (of %d)",
		ringFirst.Load(), okFirst.Load(), incomplete.Load(), transactions)
	require.EqualValues(t, 0, incomplete.Load(), "transactions with no response")
	require.EqualValues(t, transactions, ringFirst.Load(), "every transaction must see its 180 and then its 200")

	// Delivery workers exit once their queue is empty: none outlive the traffic.
	require.Eventually(t, func() bool {
		txl.respMu.Lock()
		defer txl.respMu.Unlock()
		return len(txl.respQueues) == 0
	}, 5*time.Second, 10*time.Millisecond, "response delivery workers left running")
}
