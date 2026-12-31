package simulator

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

// Receipt is one line of the receipt log.
type Receipt struct {
	Receiver string `json:"receiver"`
	Received
}

// receiptLog appends every request to a JSON Lines file. Unlike the
// in-memory history it is unbounded and survives restarts, so a
// reconciliation after an experiment sees every receipt. Lines are buffered
// and written by Flush, which the simulator calls periodically and before
// the log is read.
type receiptLog struct {
	path string
	f    *os.File
	w    *bufio.Writer
	err  error // first write error, reported by Flush
}

var ErrNoReceipts = errors.New("receipt log is not enabled")

// OpenReceipts starts appending receipts to path.
func (s *Simulator) OpenReceipts(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.receipts = &receiptLog{path: path, f: f, w: bufio.NewWriterSize(f, 256<<10)}
	return nil
}

// appendLocked adds one receipt. Callers hold s.mu.
func (s *Simulator) appendLocked(name string, rec Received) {
	l := s.receipts
	if l == nil || l.err != nil {
		return
	}
	b, err := json.Marshal(Receipt{Receiver: name, Received: rec})
	if err == nil {
		_, err = l.w.Write(append(b, '\n'))
	}
	l.err = err
}

// FlushReceipts writes buffered receipts to the file.
func (s *Simulator) FlushReceipts() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked()
}

func (s *Simulator) flushLocked() error {
	l := s.receipts
	if l == nil {
		return nil
	}
	if l.err == nil {
		l.err = l.w.Flush()
	}
	return l.err
}

// WriteReceipts copies the receipts received at or after since (all when
// since is zero) to w, in arrival order. Receipts arriving while it runs are
// not included.
func (s *Simulator) WriteReceipts(w io.Writer, since time.Time) error {
	s.mu.Lock()
	if s.receipts == nil {
		s.mu.Unlock()
		return ErrNoReceipts
	}
	err := s.flushLocked()
	var size int64
	if err == nil {
		var fi os.FileInfo
		if fi, err = s.receipts.f.Stat(); err == nil {
			size = fi.Size()
		}
	}
	path := s.receipts.path
	s.mu.Unlock()
	if err != nil {
		return err
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if since.IsZero() {
		_, err = io.Copy(w, io.LimitReader(f, size))
		return err
	}
	sc := bufio.NewScanner(io.LimitReader(f, size))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	bw := bufio.NewWriter(w)
	var head struct {
		ReceivedAt time.Time `json:"received_at"`
	}
	for sc.Scan() {
		line := sc.Bytes()
		if err := json.Unmarshal(line, &head); err != nil || head.ReceivedAt.Before(since) {
			continue
		}
		if _, err := bw.Write(append(bytes.TrimSpace(line), '\n')); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return bw.Flush()
}

// truncateLocked empties the log. Callers hold s.mu.
func (s *Simulator) truncateLocked() error {
	l := s.receipts
	if l == nil {
		return nil
	}
	l.w.Reset(l.f)
	l.err = l.f.Truncate(0)
	return l.err
}

// CloseReceipts flushes and closes the log.
func (s *Simulator) CloseReceipts() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.receipts == nil {
		return nil
	}
	err := errors.Join(s.flushLocked(), s.receipts.f.Close())
	s.receipts = nil
	return err
}
