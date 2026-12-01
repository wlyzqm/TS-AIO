# teamspeak-go local changes

Source: https://github.com/honeybbq/teamspeak-go

Pinned commit: `a334def898f4d9c518a1434a9b9e9f889dcae954` (2026-08-24).
Go sources, tests, module metadata, README and MIT LICENSE are retained.

TS-AIO changes:

- `voice.go`, `client.go`, `commands.go`: expose a construction-time voice
  receive callback with owned payloads for real receiver verification.
- `transport/handler.go`: add encrypted voice sending using the existing crypto
  implementation; preserve the original unencrypted method; reject writes on a
  closed/unconnected transport rather than dereferencing a nil connection.
- Track authenticated voice receive generations across repeated 16-bit sequence
  wraps, including late packets from the previous generation; the upstream path
  always starts at generation zero and only guesses adjacent generations.
- `helpers.go`, `commands.go`: retain the first field of parameter-only replies,
  split multi-row data correctly, exclude unsolicited initial channel lists from
  pending replies, serialize response ownership, and end a timed-out connection
  so late untagged data cannot contaminate a later command.

- `transfer.go`: bounded file-transfer I/O and cancelable upload; ignore duplicate
  transfer notifications instead of blocking the packet reader. Command reply
  correlation likewise keeps the first completed response without blocking.

The upstream library is young. These changes do not assert that long-running
audio, reconnects, packet reordering or Windows have passed live acceptance.

- Reliable packet tracking now precedes the socket write, so a fast ACK cannot
  leave a confirmed packet registered for retransmission. Retries preserve the
  exact original datagram across the handshake key transition. An incoming Init1
  clears its completed retry state before dispatching the next handshake step.
- UDP read failure closes the transport/timers and closes its producer-owned
  queue; the consumer drains pooled buffers without dispatching after close.
  Only successfully decoded packets refresh the idle receive timestamp.
- `transport/tsaio_test.go` reproduces the lost-handshake-step, immediate-ACK,
  changed-ciphertext, read-failure and queue-drain cases. `recovery_test.go` is an
  opt-in live UDP loss test (`TSAIO_TEST_RECOVERY_ADDRESS`); it drops only its own
  test connection's handshake datagrams and does not change TS configuration.

- `commands.go` exposes typed server refusals and command timeouts; handshake
  refusal closes the connection with its original reason instead of silently
  becoming a generic timeout. Timeout text omits command parameters.
- `notifications.go` / `client.go` retain explicit self-kick/ban reasons, allowing
  TS-AIO to stop retries after an administrative removal. These reasons have
  parser-to-disconnection regression tests; no real user was kicked for testing.
