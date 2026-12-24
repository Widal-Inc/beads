# Toybox fixture

`toybox-0.8.15-x86_64` is the unmodified static Linux x86-64 executable
published by Toybox at
<https://landley.net/toybox/downloads/binaries/0.8.15/toybox-x86_64>.

Its SHA-256 is
`38e03ffd8aead8ca26833e1e5c90a9ea7250f3719c29d779ebff7aa55c9d2dac`,
the existing pin in `MODULE.bazel`. The Bazel repository rule checks
that digest when materializing the executable. Keeping the exact binary
in the checkout allows the hook timeout matrix to run even when the
publisher is unreachable from a CI runner.

The upstream license for version 0.8.15 is included in `LICENSE.toybox`.
