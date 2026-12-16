package sipgo

import (
	"testing"

	"github.com/emiago/sipgo/sip"
)

// A CANCEL goes where its INVITE went (RFC 3261 §9.1). An INVITE dialled at
// an explicit destination -- an outbound proxy named without a Route header
// -- must produce a CANCEL with that same destination; before this test the
// CANCEL fell back to the Request-URI and was sent to the far end directly.
func TestNewCancelRequestKeepsInviteDestination(t *testing.T) {
	inv := newTestInvite("z9hG4bK.test", "cancel-dest@test")
	inv.SetDestination("10.1.3.24:5062")

	cancel := newCancelRequest(inv)
	if got := cancel.Destination(); got != "10.1.3.24:5062" {
		t.Fatalf("CANCEL destination = %q, want the INVITE's %q", got, "10.1.3.24:5062")
	}
	if cancel.Recipient.String() != inv.Recipient.String() {
		t.Fatalf("CANCEL Request-URI = %s, want the INVITE's %s", cancel.Recipient.String(), inv.Recipient.String())
	}

	// Without an explicit destination the CANCEL resolves like the INVITE
	// did: Route first, else the Request-URI.
	plain := newTestInvite("z9hG4bK.plain", "cancel-plain@test")
	if got := newCancelRequest(plain).Destination(); got != "203.0.113.7:5060" {
		t.Fatalf("plain CANCEL destination = %q, want the Request-URI host:port", got)
	}
}

func newTestInvite(branch, callID string) *sip.Request {
	inv := sip.NewRequest(sip.INVITE, sip.Uri{User: "alice", Host: "203.0.113.7", Port: 5060})
	via := sip.ViaHeader{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: "UDP", Host: "10.1.1.21", Port: 5080, Params: sip.NewParams()}
	via.Params.Add("branch", branch)
	from := sip.FromHeader{Address: sip.Uri{User: "bob", Host: "10.1.1.21"}, Params: sip.NewParams()}
	from.Params.Add("tag", "ft")
	inv.AppendHeader(&via)
	inv.AppendHeader(&from)
	inv.AppendHeader(&sip.ToHeader{Address: sip.Uri{User: "alice", Host: "203.0.113.7"}})
	inv.AppendHeader(sip.NewHeader("Call-ID", callID))
	return inv
}

// The dialog's CANCEL carries the INVITE's retransmission picker, so its own
// retransmissions are re-picked the same way the INVITE's were.
func TestCancelInheritsRetransmitDestination(t *testing.T) {
	inv := newTestInvite("z9hG4bK.repick", "cancel-repick@test")
	inv.SetDestination("10.1.3.24:5065")
	inv.SetRetransmitDestination(func(attempt int) string {
		return "10.1.3.25:5065"
	})

	cancel := newCancelRequest(inv)
	pick := cancel.RetransmitDestination()
	if pick == nil {
		t.Fatal("CANCEL has no retransmit destination picker")
	}
	if got := pick(1); got != "10.1.3.25:5065" {
		t.Fatalf("CANCEL picker returned %q, want the INVITE picker's %q", got, "10.1.3.25:5065")
	}

	if newCancelRequest(newTestInvite("z9hG4bK.nopick", "cancel-nopick@test")).RetransmitDestination() != nil {
		t.Fatal("CANCEL of an INVITE without a picker must have none")
	}
}

// A CANCEL carries no Contact (RFC 3261 §9.1, Table 3: Contact is not
// applicable to CANCEL). buildReq adds the UA's default Contact to in-dialog
// requests that have none; it must not add it to a CANCEL, where it would
// name an address the INVITE never advertised. Other requests keep it.
func TestCancelGetsNoDefaultContact(t *testing.T) {
	inv := newTestInvite("z9hG4bK.nocontact", "cancel-nocontact@test")
	inv.AppendHeader(&sip.CSeqHeader{SeqNo: 1, MethodName: sip.INVITE})
	inv.AppendHeader(&sip.ContactHeader{Address: sip.Uri{User: "warp", Host: "192.0.2.62", Port: 5060}})
	ringing := sip.NewResponseFromRequest(inv, 180, "Ringing", nil)
	s := &DialogClientSession{
		Dialog: Dialog{InviteRequest: inv, InviteResponse: ringing},
		UA:     &DialogUA{ContactHDR: sip.ContactHeader{Address: sip.Uri{User: "warp", Host: "198.51.100.68", Port: 5060}}},
	}
	s.lastCSeqNo.Store(1) // a live session holds the INVITE's CSeq

	cancel := newCancelRequest(inv)
	s.buildReq(cancel)
	if c := cancel.Contact(); c != nil {
		t.Fatalf("CANCEL carries Contact %q, want none", c.Value())
	}
	if cs := cancel.CSeq(); cs == nil || cs.SeqNo != 1 || cs.MethodName != sip.CANCEL {
		t.Fatalf("CANCEL CSeq = %v, want 1 CANCEL", cs)
	}

	info := sip.NewRequest(sip.INFO, inv.Recipient)
	s.buildReq(info)
	if c := info.Contact(); c == nil || c.Address.Host != "198.51.100.68" {
		t.Fatalf("INFO Contact = %v, want the UA default", c)
	}
}
