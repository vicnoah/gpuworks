//go:build linux && dqlite && hamatrix

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/proto"
)

// bigFileBytes is the size of the node file C10 reads slowly across the
// event: well above the data lane's largest window, so the agent is still
// sending when the leadership changes.
const bigFileBytes = 64 << 20

// slowReadRate is how fast C10's client reads that file: about four
// minutes for the whole of it, so the read still runs at the event after
// the other rows have begun (an event comes up to two minutes after C10
// begins).
const slowReadRate = 256 << 10

// slowReadBound bounds the slow read; a read the client itself gives up is
// a failed check, not a download the event cut.
const slowReadBound = 12 * time.Minute

// storageAcrossTheEvent is C10 under every event: storage file operations
// keep working through a change of leader. Just before the event a client
// starts downloading a large file of the first node's storage through the
// entry, reading it slowly; the check requires that download to end whole,
// or cut off with an error (never a short body answered as complete) after
// which one more download, sent again while the members answer 503, ends
// whole. After the new leader is seen, the node's file downloads at +1, +5
// and +20 s (downloadsAfterTheEvent), and a file uploaded through the entry
// is listed, downloads with its bytes, and is deleted.
func (c *handoverCluster) storageAcrossTheEvent(t *testing.T) func(t *testing.T) error {
	t.Helper()
	small, big := c.nodeFile(t), c.bigNodeFile(t)
	after := c.downloadsAfterTheEvent(t)
	led := c.led
	var read atomic.Int64
	type outcome struct {
		err  error
		data []byte
	}
	done := make(chan outcome, 1)
	go func() {
		data, err := c.slowDownload(big, &read)
		done <- outcome{err, data}
	}()
	c.arm("C10", func() (string, error) {
		select {
		case o := <-done:
			done <- o
			return "", fmt.Errorf("the slow download of %s had already ended after %d bytes: %v", big.path, len(o.data), o.err)
		default:
		}
		// The data lane's window and the sockets can hold the last 20 MiB
		// after the agent has sent them; more than that unread means the
		// agent is still sending.
		n := read.Load()
		if n == 0 || int64(big.size)-n <= 20<<20 {
			return "", fmt.Errorf("the slow download of %s has read %d of %d bytes: the agent may have sent it all", big.path, n, big.size)
		}
		return fmt.Sprintf("the slow download of %s has read %d of %d bytes", big.path, n, big.size), nil
	})
	writes := make(chan error, 1)
	go func() {
		select {
		case <-led:
		case <-time.After(5 * time.Minute):
			writes <- fmt.Errorf("no new leader was seen within 5 minutes")
			return
		}
		time.Sleep(time.Until(c.ledAt.Add(5 * time.Second)))
		writes <- c.storageWriteRoundTrip(small)
	}()
	return func(t *testing.T) error {
		var problems []string
		select {
		case o := <-done:
			switch {
			case o.err == nil && len(o.data) == big.size && sha256.Sum256(o.data) == big.sum:
				t.Logf("C10: the download in flight at the event ended whole")
			case o.err == nil:
				problems = append(problems, fmt.Sprintf("the download in flight at the event was answered complete with %d bytes, not the file's %d", len(o.data), big.size))
			case errors.Is(o.err, context.DeadlineExceeded):
				problems = append(problems, fmt.Sprintf("the download in flight at the event was still reading after %s (%d bytes)", slowReadBound, len(o.data)))
			default:
				t.Logf("C10: the download in flight at the event was cut after %d bytes: %v; downloading again", len(o.data), o.err)
				if err := c.downloadAgain(big); err != nil {
					problems = append(problems, fmt.Sprintf("the download cut at the event, sent again: %v", err))
				}
			}
		case <-time.After(slowReadBound):
			problems = append(problems, fmt.Sprintf("the download in flight at the event did not end within %s", slowReadBound))
		}
		if err := after(t); err != nil {
			problems = append(problems, err.Error())
		}
		select {
		case err := <-writes:
			if err != nil {
				problems = append(problems, err.Error())
			}
		case <-time.After(3 * time.Minute):
			problems = append(problems, "the upload, list, download and delete after the event did not end within 3 minutes")
		}
		if len(problems) > 0 {
			return fmt.Errorf("%s", strings.Join(problems, "; "))
		}
		return nil
	}
}

// bigNodeFile is a bigFileBytes file in the node file's storage, written
// once.
func (c *handoverCluster) bigNodeFile(t *testing.T) *nodeFile {
	t.Helper()
	small := c.nodeFile(t)
	f := &c.bigFile
	f.once.Do(func() {
		var storage struct {
			Path string `json:"path"`
		}
		c.api(t, http.MethodGet, fmt.Sprintf("/api/v1/storages/%d", small.storage), nil, http.StatusOK, &storage)
		content := bytes.Repeat([]byte("handover big node file\n"), bigFileBytes/23+1)[:bigFileBytes]
		if err := os.WriteFile(filepath.Join(storage.Path, "files", "big.bin"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		f.storage, f.path, f.sum, f.size = small.storage, "files/big.bin", sha256.Sum256(content), len(content)
	})
	if f.storage == 0 {
		t.Fatal("the big node file was not set up")
	}
	return f
}

// slowDownload downloads f through the entry at slowReadRate, counting
// what it read in read. It returns what it read and the error that ended
// the read, if any.
func (c *handoverCluster) slowDownload(f *nodeFile, read *atomic.Int64) ([]byte, error) {
	q := url.Values{"node_uuid": {c.agents[0].uuid}, "path": {f.path}}
	// Bounded, so a stalled stream cannot outlive the check.
	ctx, cancel := context.WithTimeout(context.Background(), slowReadBound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/v1/storages/%d/files/download?%s", c.entry.url(), f.storage, q.Encode()), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("%d %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	var out bytes.Buffer
	chunk := make([]byte, slowReadRate/10)
	for {
		n, err := resp.Body.Read(chunk)
		out.Write(chunk[:n])
		read.Add(int64(n))
		if err == io.EOF {
			return out.Bytes(), nil
		}
		if err != nil {
			if ctx.Err() != nil {
				// The client's own bound, not the event, ended the read.
				return out.Bytes(), fmt.Errorf("%w: %v", ctx.Err(), err)
			}
			return out.Bytes(), err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// downloadAgain downloads f through the entry at full speed, sent again for
// a minute only while it is refused with a reason (entryRetry).
func (c *handoverCluster) downloadAgain(f *nodeFile) error {
	q := url.Values{"node_uuid": {c.agents[0].uuid}, "path": {f.path}}
	var data []byte
	if err := c.entryRetry(http.MethodGet, fmt.Sprintf("/api/v1/storages/%d/files/download?%s", f.storage, q.Encode()), nil, http.StatusOK, &data); err != nil {
		return err
	}
	if len(data) != f.size || sha256.Sum256(data) != f.sum {
		return fmt.Errorf("200 with %d bytes, not the file's %d", len(data), f.size)
	}
	return nil
}

// storageWriteRoundTrip uploads a file to the first node's storage through
// the entry, lists it, downloads it and deletes it, each sent again for a
// minute while the members answer 503.
func (c *handoverCluster) storageWriteRoundTrip(f *nodeFile) error {
	name := fmt.Sprintf("handover-%d.bin", time.Now().UnixNano())
	rel := "files/" + name
	content := bytes.Repeat([]byte(name+"\n"), 512)
	q := url.Values{"node_uuid": {c.agents[0].uuid}, "path": {rel}}
	files := fmt.Sprintf("/api/v1/storages/%d/files", f.storage)
	// overwrite: an upload sent again after an unanswered first one may
	// find that one landed.
	upload := url.Values{"node_uuid": {c.agents[0].uuid}, "path": {rel}, "overwrite": {"true"}}
	if err := c.entryRetry(http.MethodPut, files+"/upload?"+upload.Encode(), content, http.StatusOK, nil); err != nil {
		return fmt.Errorf("upload %s after the event: %w", rel, err)
	}
	var list struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	listed := func() (bool, error) {
		list.Items = nil
		dir := url.Values{"node_uuid": {c.agents[0].uuid}, "path": {"files"}}
		if err := c.entryRetry(http.MethodGet, files+"?"+dir.Encode(), nil, http.StatusOK, &list); err != nil {
			return false, err
		}
		for _, item := range list.Items {
			if item.Name == name {
				return true, nil
			}
		}
		return false, nil
	}
	if ok, err := listed(); err != nil || !ok {
		return fmt.Errorf("list the files after uploading %s: listed %v (%v)", rel, ok, err)
	}
	uploaded := &nodeFile{storage: f.storage, path: rel, sum: sha256.Sum256(content), size: len(content)}
	if err := c.downloadAgain(uploaded); err != nil {
		return fmt.Errorf("download %s after uploading it: %w", rel, err)
	}
	if err := c.entryRetry(http.MethodDelete, files+"?"+q.Encode(), nil, http.StatusNoContent, nil); err != nil {
		return fmt.Errorf("delete %s after the event: %w", rel, err)
	}
	if ok, err := listed(); err != nil || ok {
		return fmt.Errorf("list the files after deleting %s: still listed %v (%v)", rel, ok, err)
	}
	return nil
}

// entryRetry sends one raw request through the entry; a 503 that names why
// it was refused and when to ask again (proto.RefusalHeader or Retry-After)
// is sent again for a minute, any other answer is the one the check gets
// (GWKS-799), recorded with its status, time, refusal headers and text. A
// JSON answer is decoded into out; out a *[]byte takes the body as it is.
// A DELETE answered 404 after a try that got no answer is done: that try
// may have deleted the file before its answer was lost (a refused try
// committed nothing, so a 404 after it is the answer the check gets).
func (c *handoverCluster) entryRetry(method, path string, body []byte, want int, out any) error {
	var last error
	lost := false
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(2 * time.Second) {
		answer, data, err := c.entryRequest(method, path, body)
		switch {
		case err != nil:
			// No answer at all (the member behind the entry went): the
			// request is sent again.
			last = err
			lost = true
		case answer.code == want:
			if raw, ok := out.(*[]byte); ok {
				*raw = data
				return nil
			}
			if out != nil {
				return json.Unmarshal(data, out)
			}
			return nil
		case answer.code == http.StatusNotFound && method == http.MethodDelete && lost:
			return nil
		default:
			last = answer
			if answer.code != http.StatusServiceUnavailable || !answer.refused {
				return last
			}
		}
		if time.Now().After(deadline) {
			return last
		}
	}
}

// entryRequest sends one request through the entry; answer holds the
// status and how it was answered whatever the status.
func (c *handoverCluster) entryRequest(method, path string, body []byte) (*handoverStatusError, []byte, error) {
	req, err := http.NewRequest(method, c.entry.url()+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	sent := time.Now()
	resp, err := handoverHTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	refusal, retryAfter := resp.Header.Get(proto.RefusalHeader), resp.Header.Get("Retry-After")
	answer := &handoverStatusError{method: method, path: path, member: "the entry", code: resp.StatusCode, body: bytes.TrimSpace(data[:min(len(data), 300)]),
		refused: refusal != "" || retryAfter != "", refusal: refusal, retryAfter: retryAfter, took: time.Since(sent)}
	return answer, data, err
}
