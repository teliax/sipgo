# Teliax changes to sipgo

This fork (github.com/Teliax/sipgo) carries a few changes on top of upstream
emiago/sipgo for WARP's b2bua (`services/b2bua-core`, pinned through a
`replace` in its go.mod). Each is a separate commit so it can be offered
upstream, or dropped, on its own.

Branches:

- `teliax/write-filter`: the first two commits below (WARP pinned `0309d7e`).
- `teliax/phase-c`: all six commits below, on top of `teliax/write-filter`.
  WARP pins this branch from GLPI #504 phase C.

Base: upstream `main` at `39ba2cf` (v1.5.0 + 2).

## Commits

| Commit | What it adds | Upstream |
|---|---|---|
| `b89c729` sip: add TransportWriteFilter | `TransportWriteFilter` / `WithTransportLayerWriteFilter`: an observe-only hook called with the exact bytes of every message a transport wrote (UDP, TCP/TLS, WS/WSS), after a successful write. The write-side mirror of `TransportReadFilter`; WARP's HEP capture tap uses it. | Offered as emiago/sipgo#353; closed unmerged by the maintainer on 2026-10-12 ("for SIP observability tracer should be enough"). |
| `0309d7e` dialog: CANCEL keeps the INVITE's explicit destination | The dialog client's CANCEL is sent to the INVITE's `SetDestination` address (RFC 3261 §9.1) instead of falling back to the Request-URI. | Not offered yet. |
| `6bca674` sip: deliver responses to a client transaction in arrival order | Responses for one client transaction are handled by one worker in the order the transport read them, so a 200 read just after a 180 can no longer reach the FSM first and make it drop the 180. | Not offered yet. |
| `69e655a` sip: write guard and retransmission destination | `TransportWriteGuard` / `WithTransportLayerWriteGuard`: a hook called before every write (requests and responses, UDP, TCP/TLS, WS/WSS) with the address that would be written to; a non-nil error aborts the write and is returned by `WriteMsg`, so a client transaction fails with a transport error. `wrapTransportError` keeps the cause in the error chain (`errors.Is` finds both it and `ErrTransactionTransport`). `Request.SetRetransmitDestination(func(attempt int) string)` / `RetransmitDestination()`: on UDP a client transaction's retransmissions go to the destination the function picks (attempt 1, 2, ...; "" keeps the previous one; must be an IP literal), written as a copy so the caller's request is untouched; the transaction's ACK to a non-2xx final follows the last pick; the CANCEL (both `sip` and the dialog's), the non-2xx ACK and `Clone` copy the function. | Not offered yet. |
| phase C re-ACK commit (follows `69e655a`) dialog: re-pick the destination of each re-ACK | `DialogClientSession.WriteAck`: when the ACK carries a retransmit destination picker, each re-ACK of a retransmitted 2xx is a fresh copy addressed to the pick (attempt 1, 2, ...; "" keeps the previous one; a pick that is not an IP literal fails the re-ACK and ends the dialog, like a failed write). A 2xx is retransmitted because its ACK did not arrive, so the hop that ACK went to may be gone; before this every re-ACK went to the same place. | Not offered yet. |
| `650fb9f` dialog: a CANCEL gets no default Contact | `DialogClientSession` request building no longer adds the `DialogUA`'s default Contact to a CANCEL (RFC 3261 §9.1: Contact is not applicable to CANCEL). The default can name an address the INVITE never advertised: WARP's vendor CANCELs named the vendor ingress address, not the leg's egress identity. Other requests keep the default. | Not offered yet. |

The write guard and the retransmission destination are in one commit; the
table lists them as one row. WARP's b2bua uses the guard to refuse any
vendor-bound request that is not addressed to an lb relay port, and the
retransmission destination to re-pick the lb pod for each retransmission
and each re-ACK.

## Tests

`go test ./... -count=1 -race` has failures that predate the phase C commit
(the same ones on `0309d7e`, `6bca674` and `69e655a`) and are left alone:

- `TestServerTransactionRespondRejectsCRLF` panics (nil dereference in
  `spinFsmUnsafe`) and aborts the `sip` package run; use
  `-skip TestServerTransactionRespondRejectsCRLF` to see the rest.
- `TestTransportLayerClientConnectionReuse` and `...NoReuse` report a data
  race (the test's `reflect.DeepEqual` reads a live connection); a stray
  report can be attributed to whichever test is running when it is printed.
- The root package needs `testdata/certs`, which is gitignored: generate it
  with `testdata/generate_certs.sh` (Homebrew openssl; macOS LibreSSL cannot
  make Ed25519 keys).
