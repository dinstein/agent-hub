# The test infrastructure

## internal/testutil/fakemcp

Use the same fault script in process or over stdio. Use the subprocess driver for the modern
handshake. The in-process driver cannot implement the transport’s negotiation seam.

## internal/depguardtest

The proof runs against a disposable copy. Writing temporary import violations into the real
checkout raced with concurrent package builds and broke unrelated tests.

## test/e2e

The daemon does not publish a dynamically assigned data-plane address. The tests reserve and
release an address before starting it. For lazy discovery, wait for `search_tools` to find a
tool before asserting that a configuration change hides it.

Assert disclosure against raw command output. A decoder can discard the field that leaked. When
testing a selector, check both for the selected marker and for the absence of the excluded marker.

A failed precondition must fail the test at the point of failure. For a hang, keep the gateway
stack dump emitted by the test timeout.
