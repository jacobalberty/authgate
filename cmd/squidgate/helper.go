package main

import (
	"bufio"
	"fmt"
	"io"
	"sync"

	"github.com/jacobalberty/authgate/internal/client/peers"
)

// directory is implemented by peers.Directory.
type directory interface {
	Lookup(peers.Query) (peers.Membership, error)
	Wait(peers.Query) (peers.Membership, error)
}

type helper struct {
	dir directory
	// concurrent means that each request starts with a channel, and that
	// replies may be sent in any order.
	concurrent bool
	// waiting limits how many requests wait for the API at the same time.
	waiting chan struct{}
	errOut  io.Writer

	pending sync.WaitGroup

	mu       sync.Mutex // guards the fields below
	out      io.Writer
	buf      []byte
	writeErr error
}

// newHelper returns a helper without a directory, which must be set before use.
// concurrency is the number of channels Squid uses, or 0 for none.
func newHelper(concurrency int, out, errOut io.Writer) *helper {
	return &helper{
		concurrent: concurrency > 0,
		waiting:    make(chan struct{}, concurrency),
		out:        out,
		errOut:     errOut,
	}
}

// serve answers every line read from in with exactly one line on out, which is
// what keeps Squid's requests and our replies in step.
func (h *helper) serve(in io.Reader) error {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		h.handle(scanner.Bytes())
	}
	h.pending.Wait()
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading request: %w", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writeErr
}

// handle answers one request. It modifies line and does not keep it. Answering
// from memory does not allocate.
func (h *helper) handle(line []byte) {
	req, err := parseRequest(line, h.concurrent)
	if err != nil {
		h.reply(req.channel, peers.Unknown, err)
		return
	}

	membership, err := h.dir.Lookup(req.query)
	switch {
	case err != nil || membership != peers.Unknown:
		h.reply(req.channel, membership, err)
	case h.concurrent:
		// Do not hold up the other channels.
		h.waitAsync(req.clone())
	default:
		h.wait(req)
	}
}

func (h *helper) wait(req request) {
	membership, err := h.dir.Wait(req.query)
	h.reply(req.channel, membership, err)
}

func (h *helper) waitAsync(req request) {
	// Squid has at most one request per channel, so this only blocks if it was
	// configured with more channels than we were.
	h.waiting <- struct{}{}
	h.pending.Go(func() {
		defer func() { <-h.waiting }()
		h.wait(req)
	})
}

func (h *helper) reply(channel []byte, membership peers.Membership, err error) {
	if err != nil {
		h.logf("error checking group: %v", err)
		membership = peers.Unknown
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf = appendReply(h.buf[:0], channel, membership)
	if _, err := h.out.Write(h.buf); err != nil && h.writeErr == nil {
		h.writeErr = fmt.Errorf("error writing reply: %w", err)
	}
}

func (h *helper) logf(format string, args ...any) {
	// One write per message, so that concurrent messages do not mix.
	io.WriteString(h.errOut, "squidgate: "+fmt.Sprintf(format, args...)+"\n")
}
