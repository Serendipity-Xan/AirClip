package protocol

// VerifiedFileIngestor accepts a closed staging file and its locally computed
// SHA-256. The optional check must be nonblocking and runs just before commit.
type VerifiedFileIngestor interface {
	IngestVerifiedFile(meta TransferMeta, path string, size int64, digest [32]byte, check func() error) error
}

// ReceiveTracker keeps the atomic batch alive until the transport finishes.
type ReceiveTracker interface {
	BeginReceive(TransferMeta) func()
}
