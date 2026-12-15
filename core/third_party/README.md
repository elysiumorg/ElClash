# Vendored Go modules

## ElyCore

`elysiumorg/ElyCore` v1.19.35-r2 is vendored in `elysium-core/` and used by
`go.windows.mod` for Windows amd64. Other targets use the Prizrak-Core release
pinned in `go.mod`.

## Historical sing-tun patch

The local copy of `github.com/metacubex/sing-tun v0.4.29` patched macOS DNS
flushing so the `dscacheutil` child was reaped. Both modfiles now use the
upstream v0.4.30, which calls `Wait` after a successful `Start`.
