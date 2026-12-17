package modelsync

import "errors"

// Why a receiver ended without the whole archive. The target reads them with
// errors.Is to give its failure report a code; the error text is unchanged.
var (
	// ErrReceiveInterrupted: the archive stopped arriving: the stream broke
	// or ended early, the connection failed before the archive started, or
	// the receiver expired before a source connected.
	ErrReceiveInterrupted = errors.New("the archive stopped arriving")
	// ErrArchiveTooLarge: more bytes arrived than the receiver's limit.
	ErrArchiveTooLarge = errors.New("the archive exceeds the transfer limit")
)

// classified is err marked as kind without changing its text: errors.Is
// matches kind and everything err wraps.
type classified struct{ err, kind error }

func (e *classified) Error() string   { return e.err.Error() }
func (e *classified) Unwrap() []error { return []error{e.err, e.kind} }

func classify(err, kind error) error {
	if err == nil || errors.Is(err, kind) {
		return err
	}
	return &classified{err: err, kind: kind}
}
