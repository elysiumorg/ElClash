//go:build elysium_core

package core

var zapret2WorkerRSS = func() uint64 { return 0 }

// SetZapret2WorkerRSS registers the worker RSS reader before the server starts.
func SetZapret2WorkerRSS(readRSS func() uint64) {
	zapret2WorkerRSS = readRSS
}
