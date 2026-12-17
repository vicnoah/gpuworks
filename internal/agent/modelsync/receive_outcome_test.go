package modelsync

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"
)

// The receiver says why it ended the way the target's report needs: a
// stream that stopped before the whole archive arrived, or a receiver that
// expired, is ErrReceiveInterrupted; an archive over the limit is
// ErrArchiveTooLarge; a failure of the receive callback itself is neither.
// The error text stays as it was (GWKS-1048).
//
// go test ./internal/agent/modelsync -run '^TestReceiverEndingsAreClassified$' -count=1
func TestReceiverEndingsAreClassified(t *testing.T) {
	t.Run("expired before the source connected", func(t *testing.T) {
		receiver, err := StartReceiver(context.Background(), ReceiveOptions{
			BindHost: "127.0.0.1", Token: "token", TTL: 50 * time.Millisecond,
			Receive: func(context.Context, io.Reader) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(receiver.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err = receiver.Wait(ctx)
		if !errors.Is(err, ErrReceiveInterrupted) || errors.Is(err, ErrArchiveTooLarge) || err.Error() != "model sync receiver expired" {
			t.Fatalf("receiver error = %v, want the expiry, interrupted", err)
		}
	})

	t.Run("stream stopped mid archive", func(t *testing.T) {
		receiver, err := StartReceiver(context.Background(), ReceiveOptions{
			BindHost: "127.0.0.1", Token: "token",
			Receive: func(_ context.Context, r io.Reader) error {
				_, err := io.Copy(io.Discard, r)
				return err
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(receiver.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, err := dialPinned(ctx, receiver.Endpoints, nil, receiver.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := writeJSONLine(conn, header{Magic: protocolMagic, Token: "token"}); err != nil {
			t.Fatal(err)
		}
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], 10)
		if _, err := conn.Write(append(size[:], 'x')); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		_, err = receiver.Wait(ctx)
		if !errors.Is(err, ErrReceiveInterrupted) || !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrArchiveTooLarge) {
			t.Fatalf("receiver error = %v, want a truncated stream, interrupted", err)
		}
	})

	t.Run("archive over the limit", func(t *testing.T) {
		receiver, err := StartReceiver(context.Background(), ReceiveOptions{
			BindHost: "127.0.0.1", Token: "token", MaxBytes: 8,
			Receive: func(_ context.Context, r io.Reader) error {
				_, err := io.Copy(io.Discard, r)
				return err
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(receiver.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = Send(ctx, receiver.Endpoints, nil, "token", receiver.Fingerprint, func(w io.Writer) error {
			_, err := io.WriteString(w, "payload larger than limit")
			return err
		})
		_, err = receiver.Wait(ctx)
		if !errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrReceiveInterrupted) || err.Error() != "model sync archive exceeds 8-byte limit" {
			t.Fatalf("receiver error = %v, want the limit, too large", err)
		}
	})

	t.Run("the receive callback failed", func(t *testing.T) {
		written := errors.New("write model file: no space left on device")
		receiver, err := StartReceiver(context.Background(), ReceiveOptions{
			BindHost: "127.0.0.1", Token: "token",
			Receive: func(_ context.Context, r io.Reader) error {
				if _, err := io.Copy(io.Discard, r); err != nil {
					return err
				}
				return written
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(receiver.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = Send(ctx, receiver.Endpoints, nil, "token", receiver.Fingerprint, func(w io.Writer) error {
			_, err := io.WriteString(w, "whole archive")
			return err
		})
		_, err = receiver.Wait(ctx)
		if !errors.Is(err, written) || errors.Is(err, ErrReceiveInterrupted) || errors.Is(err, ErrArchiveTooLarge) {
			t.Fatalf("receiver error = %v, want the callback's own failure, unclassified", err)
		}
	})
}
