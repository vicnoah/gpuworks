package messages

// Peer transfer observation and outcome codes. PEER_RELAY_BUSY lives with its
// sentinel error in error.go.
const (
	ErrorPeerTransferObservationUnavailable = "PEER_TRANSFER_OBSERVATION_UNAVAILABLE"
	ErrorPeerTransferQueryInvalid           = "PEER_TRANSFER_QUERY_INVALID"
	// ErrorPeerTransferCanceled is carried by transfer_error_code on a canceled ledger row.
	ErrorPeerTransferCanceled = "PEER_TRANSFER_CANCELED"
	// ErrorPeerTransferInterrupted is carried by transfer_error_code on a
	// peer copy whose coordinator ended without recording an outcome (the
	// server stopped, or its leadership term ended), and whose source or
	// target did not reconnect to the server that took the copy over. The
	// row can be retried.
	ErrorPeerTransferInterrupted = "PEER_TRANSFER_INTERRUPTED"
	// ErrorPeerDirectConnectFailed is carried by transfer_error_code on a
	// failed image copy whose source could not connect to the target and that
	// was not relayed; message holds the dial error.
	ErrorPeerDirectConnectFailed = "PEER_DIRECT_CONNECT_FAILED"
	// ErrorImageRefetchFailed is carried by transfer_error_code on a present
	// image row whose forced re-fetch failed: the node keeps the image it had,
	// and message holds why the attempt failed.
	ErrorImageRefetchFailed = "IMAGE_REFETCH_FAILED"
)
